package agent

import (
	"slices"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
)

// builtInTools are the router's own tools (harness.DefaultTools) that the agent takes the calls
// to by name, each with what it does: callTool runs the built-in tool when the session can, and
// availableTools drops the tool when it cannot, as end_call in a written conversation. In most
// sessions a tool of the caller's own by one of these names is replaced by the built-in one.
// The exceptions: a call of the caller's tool that asks an approval question runs the caller's
// function once it is approved (askApproval), and a session that declares its own transfer
// has the model offered that declaration in place of the config's transfer destinations,
// though the router still runs the transfer (session.Spec.destinations).
//
// The router's other tools are not here, because a caller's tool by the same name still runs:
// the agent offers its own load_skill, run_code, confirm_tool_call and forget_memories only
// when no tool of the caller's has the name, takes generate_image only from a written agent
// that draws, and delegate_skill and cancel_skill only from a speech-to-speech model.
var builtInTools = map[string]string{
	toolTransfer: "transfers the call to a person",
	toolPress:    "presses keys on the call",
	toolEndCall:  "ends the call",
	toolLookup:   "searches the knowledge base",
	toolSearch:   "searches the web",
}

// OnlyItsOwn reports whether an agent runs the tool called name itself, for its own conversation
// only, so an inline subagent cannot have it. lookup and search are run by the subagent itself.
func OnlyItsOwn(name string) bool {
	switch name {
	case toolLookup, toolSearch:
		return false
	case sandbox.ToolName, GenerateImageTool, forgetMemoriesTool, confirmTool, harness.LoadSkillTool, delegateSkill, cancelSkill:
		return true
	}
	_, builtIn := builtInTools[name]
	return builtIn || slices.Contains(harness.DeferredToolNames, name)
}

// BuiltInTool reports what the router's built-in tool called name does, and whether there is
// one that takes the calls by that name, in place of a tool of the caller's own in most sessions.
func BuiltInTool(name string) (string, bool) {
	does, ok := builtInTools[name]
	return does, ok
}
