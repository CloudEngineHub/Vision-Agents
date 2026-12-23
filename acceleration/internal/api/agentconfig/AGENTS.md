# internal/api/agentconfig

This package finds the agent config a request names (`Resolve`) and turns config fields from a request into what the store keeps. It also checks the `floor_control` in a request and says why it is refused (`FloorRefusal`, `SessionFloorRefusal`, `FloorComplaint`). It turns a transcriber refused for an stt that does not exist into the 400 `validation_failed` that names the field (`STTRefusal`).

Every command below runs from `acceleration/`.

## Rules

- **This package does not import `sessions/payload`.** Code that has nothing to do with sessions, such as phone and scheduled tasks, uses it. Check it with `go list -f '{{join .Imports "\n"}}' ./internal/api/agentconfig | grep sessions`, which must print nothing.
- **`Resolve` reads the caller's teams before it reads a config.** When the teams cannot be read, the caller then gets the same answer whether the config exists or not. `TestAFailedReadAnswersAlikeForAConfigThatExistsAndOneThatDoesNot` in `TestAgentTeamsSuite` covers this; it needs `-tags integration`, Postgres and Redis.

## Tests

`go test ./internal/api/agentconfig`. Testify suites, no mocks (`.claude/skills/go-testing/SKILL.md`).
