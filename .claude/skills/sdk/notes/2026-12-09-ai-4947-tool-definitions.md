A tool group (`ToolGroup` on `AgentConfigRequest`, `AgentConfigPatch`, `SyncAgentRequest` and `AgentConfig`) gains an optional `definitions` list: one `ToolDefinition` for each function in the group's `tools` that a device runs, with `name`, `description`, `parameters` (a JSON Schema object), `display_title` and `approval` (the `SessionToolApproval` a session tool takes). A definition whose name the group's `tools` does not list, or a second definition of one name, is a 400 `validation_failed` naming `tools.<i>.definitions.<j>.name`. A definition's `description` has at most 4096 characters, and its `parameters` at most 64 KiB as JSON and 32 levels of nesting (a 400 `validation_failed` naming the field). A group without definitions is sent and read back as before. The router stores the definitions and does not use them yet.

In agent.yaml they are written under the group, with nested block mappings as people write YAML:

```yaml
tools:
  - name: device
    tools: [get_location]
    definitions:
      - name: get_location
        description: Where the person is, as a city.
        display_title: Checking your location
        parameters:
          type: object
          properties:
            purpose: {type: string}
          required: [purpose]
        approval:
          title: Share your location?
          reason_argument: purpose
```

Go reads and syncs them (`agents.ToolGroupSettings.Definitions`, `sdks/go/agents/folder.go`; unknown keys in a definition or an approval are refused) and JavaScript does the same (`sdks/js/src/folder.ts`, which now reads nested block YAML with typed scalars and blank lines inside a block). The schema keeps its numbers and booleans as YAML types them: `minimum: 1` is a number and `additionalProperties: false` a boolean. Every generated client has `ToolDefinition`; Swift, Kotlin and Dart have nothing to regenerate, since configs are server side.

Other SDKs need to update: Python (`plugins/stream` folder sync, which refuses `definitions` as an unknown tool group key today), .NET, Ruby, Rust and PHP read `definitions:` under each tool group in their folder sync and send it. The Stream CLI (GetStream/cli `internal/agentrc`) refuses the key too, so `crew_assistant` and `android_lix`, which it syncs, need a CLI that reads it.
