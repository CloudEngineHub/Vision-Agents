package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
)

// Every tool of the built-in set is answered by name before the tool runner, so a caller's tool
// by one of those names never runs.
func TestEveryDefaultToolIsABuiltInTool(t *testing.T) {
	defaults, err := harness.DefaultTools()
	require.NoError(t, err)
	require.NotEmpty(t, defaults.Tools)

	for _, tool := range defaults.Tools {
		_, builtIn := BuiltInTool(tool.Name)
		require.True(t, builtIn, tool.Name)
	}
}

// A caller's tool by these names still runs: the agent asks the caller for video frames,
// offers its own tool by the name only when the caller declared none, or takes the name only
// from some sessions.
func TestToolsTheCallerMayNameAreNotBuiltIn(t *testing.T) {
	for _, name := range []string{
		VideoFramesTool, harness.LoadSkillTool, "schedule_task", confirmTool, forgetMemoriesTool,
		GenerateImageTool, delegateSkill, cancelSkill, harness.SearchToolName,
	} {
		_, builtIn := BuiltInTool(name)
		require.False(t, builtIn, name)
	}
}
