package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
)

// forgetMemoriesTool is the built-in tool that deletes the notes the agent recalled about the
// person it is talking to, when they ask it to forget something.
const forgetMemoriesTool = "forget_memories"

// cannotForget follows the notes of an agent that is not offered forget_memories and has no
// tool of the caller's by that name: the person asking it to forget something must not be told
// it did.
const cannotForget = "You cannot delete these notes. If the person asks you to forget something, " +
	"say you cannot do that here, and never say that anything was forgotten or removed."

// forgetMemoriesToolDefinition is forget_memories as the model is offered it.
func forgetMemoriesToolDefinition() harness.Tool {
	return harness.Tool{
		Name: forgetMemoriesTool,
		Description: "Delete notes kept about the person you are talking to, so they are never recalled again. " +
			"Call it when they ask you to forget or delete something about them, with the id in brackets of " +
			"every note that says it. Only the notes listed in your instructions can be deleted. Never say " +
			"that something was forgotten or removed unless this tool said it deleted it.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ids": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"minItems":    1,
					"description": "The ids in brackets of the notes to delete.",
				},
			},
			"required": []string{"ids"},
		},
		DisplayTitle: "Forgetting",
	}
}

// notesPrompt renders notes for the instructions: under their handles when the agent is offered
// forget_memories, as they are when a tool of the caller's has the name, which is left to say
// what it does, and with cannotForget otherwise.
func notesPrompt(notes []memory.Memory, forgets, callerForgets bool) string {
	if forgets {
		return memory.Prompt(notes, forgetMemoriesTool)
	}
	prompt := memory.Prompt(notes, "")
	if prompt != "" && !callerForgets {
		prompt += "\n" + cannotForget
	}
	return prompt
}

// renderNotes renders the notes the agent holds into its instructions, for the tools it has now.
// The tools are read under mu, so a rendering for tools SetTools has since replaced cannot be
// written after the one for the new tools.
func (a *Agent) renderNotes() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recalled = notesPrompt(a.notes, a.forgets(), a.callerForgets())
}

// forgets reports whether this agent is offered forget_memories: it recalls memories about one
// person of the customer's, so a deletion it makes reaches only that person's notes, the session
// is not incognito, which changes nothing that is kept, and no tool of the caller's has the name.
// Without a user the memories are the whole customer's, which nobody in one conversation may
// delete.
func (a *Agent) forgets() bool {
	if a.memory == nil || a.options.MemoryUserID == "" || a.options.Incognito {
		return false
	}
	return !a.callerForgets()
}

// callerForgets reports whether a tool of the caller's, offered or deferred, is named
// forget_memories.
func (a *Agent) callerForgets() bool {
	tools := a.tools()
	_, taken := tools.Lookup(forgetMemoriesTool)
	return taken || slices.ContainsFunc(tools.Deferred, func(tool harness.Tool) bool { return tool.Name == forgetMemoriesTool })
}

// forgetMemories deletes the notes the model names by their handles.
//
// Only a note this agent recalled can be named: the recall was asked of the store under the
// session's own scope (its customer, user and labels), so a handle that is not one of them,
// such as a raw id of another user's memory, deletes nothing. A note may repeat anything said
// in an earlier conversation, so one written to make the model call this can only delete the
// same person's notes.
//
// The turn that asked is forgotten as well, since the store would otherwise extract what the
// person asked to have forgotten out of the request itself.
func (a *Agent) forgetMemories(ctx context.Context, call llm.ToolCall) (string, error) {
	var arguments struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &arguments); err != nil {
		return "", harness.Correctable(fmt.Errorf("agent: could not read the %s arguments: %w", forgetMemoriesTool, err))
	}
	a.mu.Lock()
	byHandle := make(map[string]string, len(a.notes))
	for _, note := range a.notes {
		byHandle[memory.Handle(note.ID)] = note.ID
	}
	a.mu.Unlock()
	var ids, unknown []string
	for _, handle := range arguments.IDs {
		handle = strings.Trim(strings.TrimSpace(handle), "[]")
		id, known := byHandle[handle]
		switch {
		case !known:
			unknown = append(unknown, handle)
		case !slices.Contains(ids, id):
			ids = append(ids, id)
		}
	}
	if len(unknown) > 0 || len(ids) == 0 {
		return "", harness.Correctable(fmt.Errorf("nothing was deleted, since only the ids in brackets of the "+
			"notes listed in your instructions can be deleted and %q is not one of them. Do not say anything was "+
			"forgotten", cmp.Or(strings.Join(unknown, ", "), "an empty list")))
	}
	if !a.memory.Delete(ctx, ids) {
		// The model is told in words it can pass on; what broke is for the logs.
		return "Nothing was deleted: the notes could not be deleted just now. Tell the person, and do not " +
			"say anything was forgotten.", nil
	}
	a.mu.Lock()
	a.notes = slices.DeleteFunc(a.notes, func(note memory.Memory) bool { return slices.Contains(ids, note.ID) })
	a.mu.Unlock()
	a.renderNotes()
	a.memory.Forget([]string{call.TurnID})
	if len(ids) == 1 {
		return "Deleted 1 note. It will not be recalled again.", nil
	}
	return fmt.Sprintf("Deleted %d notes. They will not be recalled again.", len(ids)), nil
}
