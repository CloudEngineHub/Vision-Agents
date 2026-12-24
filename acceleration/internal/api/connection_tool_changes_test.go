//go:build integration

package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/uptrace/bun"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// baseToolsDigest is the tools_digest of the fake's two tools, as base answers it.
const baseToolsDigest = "32500f3fae086f0dc7a845b2474495444f39ba84bb098425255d4702422c6a84"

// instructionsToQuoteIDs is what the fake server says in its instructions in these tests.
const instructionsToQuoteIDs = "Quote ticket ids whole."

// datesAreUTC is the instructions that a connection is pinned at in these tests, before the fake changes them.
const datesAreUTC = "Dates are UTC."

// The digests that echo and fail are pinned at in these tests.
const (
	pinnedEchoDigest = "pinned-echo"
	pinnedFailDigest = "pinned-fail"
)

// TestAValidateShowsThePinnedAndTheListedVersionOfEachChangedTool: the pins of echo and fail kept
// the definitions they were pinned at, so both are shown next to the version listed now.
func (s *ConnectionToolsSuite) TestAValidateShowsThePinnedAndTheListedVersionOfEachChangedTool() {
	id := s.connected(bearer.Name)
	s.validate(id)
	echo, fail := s.listedTool(id, "echo"), s.listedTool(id, "fail")
	pinned := s.pinDefinitions(id)

	answer := s.validateAnswer(id)

	s.Equal([]any{
		map[string]any{"name": "echo",
			"pinned": shown(pinned["echo"]),
			"listed": map[string]any{"description": echo.Description, "input_schema": echo.InputSchema, "schema_digest": echo.SchemaDigest}},
		map[string]any{"name": "fail",
			"pinned": shown(pinned["fail"]),
			"listed": map[string]any{"description": fail.Description, "input_schema": fail.InputSchema, "schema_digest": fail.SchemaDigest}},
	}, answer["tool_changes"])
	s.NotContains(answer, "instructions_change")
	s.Equal([]any{"echo", "fail"}, answer["changed_tools"])
}

// TestAValidateShowsOnlyTheDigestOfAPinAnEarlierReleaseMoved: a router of an earlier release changed
// the digest of fail's pin and left its definition, so only the digest is shown for fail. echo's
// pin is as it was written, and is shown with its definition.
func (s *ConnectionToolsSuite) TestAValidateShowsOnlyTheDigestOfAPinAnEarlierReleaseMoved() {
	id := s.connected(bearer.Name)
	s.validate(id)
	pinned := s.pinDefinitions(id)
	_, err := s.store.GlobalDB().NewUpdate().Table("connector_tool_pins").Set("schema_digest = ?", "moved-by-an-old-router").
		Where("connection_id = ? AND tool_name = ?", id, "fail").Exec(context.Background())
	s.Require().NoError(err)

	changes := s.validateAnswer(id)["tool_changes"].([]any)

	s.Require().Len(changes, 2)
	s.Equal(shown(pinned["echo"]), changes[0].(map[string]any)["pinned"])
	s.Equal(map[string]any{"schema_digest": "moved-by-an-old-router"}, changes[1].(map[string]any)["pinned"])
}

// TestAPinStoredBeforePinsKeptDefinitionsShowsOnlyItsDigest: a router of an earlier release wrote
// the pins of echo and fail with no definition, so only their digests are shown.
func (s *ConnectionToolsSuite) TestAPinStoredBeforePinsKeptDefinitionsShowsOnlyItsDigest() {
	id := s.connected(bearer.Name)
	s.validate(id)
	s.pinKeepingNothing(id, map[string]string{"echo": pinnedEchoDigest, "fail": pinnedFailDigest})

	changes := s.validateAnswer(id)["tool_changes"].([]any)

	s.Require().Len(changes, 2)
	s.Equal(map[string]any{"schema_digest": pinnedEchoDigest}, changes[0].(map[string]any)["pinned"])
	s.Equal(map[string]any{"schema_digest": pinnedFailDigest}, changes[1].(map[string]any)["pinned"])
}

// TestAPinWhoseKeptDescriptionIsEmptyShowsItEmpty: a tool may have no description, which is not the
// same as a pin that kept none.
func (s *ConnectionToolsSuite) TestAPinWhoseKeptDescriptionIsEmptyShowsItEmpty() {
	id := s.connected(bearer.Name)
	s.validate(id)
	s.pin(id, map[string]string{"echo": pinnedEchoDigest, "fail": pinnedFailDigest})

	changes := s.validateAnswer(id)["tool_changes"].([]any)

	s.Require().Len(changes, 2)
	s.Equal(map[string]any{"description": "", "schema_digest": pinnedEchoDigest}, changes[0].(map[string]any)["pinned"])
	s.Equal(map[string]any{"description": "", "schema_digest": pinnedFailDigest}, changes[1].(map[string]any)["pinned"])
}

// TestAValidateShowsThePinnedAndTheListedInstructions: the instructions are not a tool, so they are
// not in tool_changes.
func (s *ConnectionToolsSuite) TestAValidateShowsThePinnedAndTheListedInstructions() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		core.InstructionsPin: {SchemaDigest: core.InstructionsDigest(datesAreUTC), Description: datesAreUTC},
	})
	s.Require().NoError(err)

	answer := s.validateAnswer(id)

	s.Equal(map[string]any{
		"pinned": map[string]any{"text": datesAreUTC, "digest": core.InstructionsDigest(datesAreUTC)},
		"listed": map[string]any{"text": instructionsToQuoteIDs, "digest": core.InstructionsDigest(instructionsToQuoteIDs)}},
		answer["instructions_change"])
	s.NotContains(answer, "tool_changes")
	s.Equal([]any{core.InstructionsPin}, answer["changed_tools"])
}

// TestAValidateShowsChangedToolsAndChangedInstructionsInOneAnswer: tool_changes has the tools and
// instructions_change has the instructions, and changed_tools names all three.
func (s *ConnectionToolsSuite) TestAValidateShowsChangedToolsAndChangedInstructionsInOneAnswer() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	s.validate(id)
	echo, fail := s.listedTool(id, "echo"), s.listedTool(id, "fail")
	pinned := s.pinDefinitions(id)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		core.InstructionsPin: {SchemaDigest: core.InstructionsDigest(datesAreUTC), Description: datesAreUTC},
	})
	s.Require().NoError(err)

	answer := s.validateAnswer(id)

	s.Equal([]any{core.InstructionsPin, "echo", "fail"}, answer["changed_tools"])
	s.Equal([]any{
		map[string]any{"name": "echo", "pinned": shown(pinned["echo"]),
			"listed": map[string]any{"description": echo.Description, "input_schema": echo.InputSchema, "schema_digest": echo.SchemaDigest}},
		map[string]any{"name": "fail", "pinned": shown(pinned["fail"]),
			"listed": map[string]any{"description": fail.Description, "input_schema": fail.InputSchema, "schema_digest": fail.SchemaDigest}},
	}, answer["tool_changes"])
	s.Equal(map[string]any{
		"pinned": map[string]any{"text": datesAreUTC, "digest": core.InstructionsDigest(datesAreUTC)},
		"listed": map[string]any{"text": instructionsToQuoteIDs, "digest": core.InstructionsDigest(instructionsToQuoteIDs)}},
		answer["instructions_change"])
}

// TestAValidateShowsOnlyTheDigestOfInstructionsPinnedWithoutText: a router of an earlier release
// pinned the instructions with no text.
func (s *ConnectionToolsSuite) TestAValidateShowsOnlyTheDigestOfInstructionsPinnedWithoutText() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	s.pinKeepingNothing(id, map[string]string{core.InstructionsPin: pinnedBefore})

	answer := s.validateAnswer(id)

	s.Equal(map[string]any{
		"pinned": map[string]any{"digest": pinnedBefore},
		"listed": map[string]any{"text": instructionsToQuoteIDs, "digest": core.InstructionsDigest(instructionsToQuoteIDs)}},
		answer["instructions_change"])
}

// TestEveryOtherValidateAnswerIsAsOnBase is the control: a validate answers as it did before this
// change. A needs_reapproval answer also has tool_changes or instructions_change. The expected
// bodies leave out the connection id and the times.
func (s *ConnectionToolsSuite) TestEveryOtherValidateAnswerIsAsOnBase() {
	approved := s.builtInConnected()
	s.validate(approved)
	s.pin(approved, map[string]string{"echo": pinnedBefore})
	s.seedApproval(2, "", "    tools:\n      - name: echo\n        approved_digests: ["+s.listedDigests(approved)["echo"]+"]\n")
	changed := s.connected(bearer.Name)
	s.pin(changed, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	said := s.connected(bearer.Name)
	s.pin(said, map[string]string{core.InstructionsPin: pinnedBefore})

	approvedAnswer, changedAnswer, saidAnswer := s.validateAnswer(approved), s.validateAnswer(changed), s.validateAnswer(said)

	s.Equal(map[string]any{"status": "connected", "tools_digest": baseToolsDigest}, approvedAnswer)
	s.Contains(changedAnswer, "tool_changes")
	delete(changedAnswer, "tool_changes")
	s.Equal(map[string]any{"changed_tools": []any{"echo", "fail"}, "code": "connector_tool_schema_changed",
		"error":  `the provider changed the pinned tools or instructions "echo", "fail": approve them with POST /v1/agents/connections/{id}/tools/approve`,
		"status": "needs_reapproval", "tools_digest": baseToolsDigest}, changedAnswer)
	s.Contains(saidAnswer, "instructions_change")
	delete(saidAnswer, "instructions_change")
	s.Equal(map[string]any{"changed_tools": []any{"(instructions)"}, "code": "connector_tool_schema_changed",
		"error":  `the provider changed the pinned tools or instructions "(instructions)": approve them with POST /v1/agents/connections/{id}/tools/approve`,
		"status": "needs_reapproval", "tools_digest": baseToolsDigest}, saidAnswer)
}

// TestAnApprovePinsTheVersionTheProviderListsNow: after an approve, the pin keeps the tool and the
// instructions as the provider lists them now.
func (s *ConnectionToolsSuite) TestAnApprovePinsTheVersionTheProviderListsNow() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, core.InstructionsPin: pinnedBefore})
	s.validate(id)
	echo := s.listedTool(id, "echo")
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	s.Require().NotNil(tools.Instructions)
	approval := s.approval(id, "echo")
	approval["tools"] = append(approval["tools"].([]map[string]string),
		map[string]string{"name": core.InstructionsPin, "schema_digest": tools.Instructions.Digest})
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/connections/"+id+"/tools/approve", approval, nil))

	pins, err := s.store.ConnectorToolPins.SelectPins(context.Background(), id, s.connectedAt(id))
	s.Require().NoError(err)
	echoPin, echoKept := pins["echo"].KeptDefinition()
	instructionsPin, instructionsKept := pins[core.InstructionsPin].KeptDefinition()

	s.True(echoKept)
	s.Equal(store.PinnedDefinition{SchemaDigest: echo.SchemaDigest, Description: echo.Description, InputSchema: echo.InputSchema}, echoPin)
	s.True(instructionsKept)
	s.Equal(store.PinnedDefinition{SchemaDigest: tools.Instructions.Digest, Description: instructionsToQuoteIDs}, instructionsPin)
}

// pinDefinitions pins echo and fail of the connection at digests of their own, with a description and
// an input schema, as a session pins them. It returns what it pinned.
func (s *ConnectionToolsSuite) pinDefinitions(id string) map[string]store.PinnedDefinition {
	oldSchema := map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}
	pinned := map[string]store.PinnedDefinition{
		"echo": {SchemaDigest: pinnedEchoDigest, Description: "Repeats the text.", InputSchema: oldSchema},
		"fail": {SchemaDigest: pinnedFailDigest, Description: "Fails on purpose.", InputSchema: oldSchema},
	}
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), pinned)
	s.Require().NoError(err)
	return pinned
}

// shown is the pinned version of a tool as a client reads it in tool_changes.
func shown(definition store.PinnedDefinition) map[string]any {
	return map[string]any{"description": definition.Description, "input_schema": definition.InputSchema, "schema_digest": definition.SchemaDigest}
}

// pinKeepingNothing pins the connection's tools at digests with no definition, as a router of an
// earlier release pins them.
func (s *ConnectionToolsSuite) pinKeepingNothing(id string, digests map[string]string) {
	s.pin(id, digests)
	_, err := s.store.GlobalDB().NewUpdate().Table("connector_tool_pins").Set("definition = NULL").
		Where("connection_id = ? AND tool_name IN (?)", id, bun.In(slices.Collect(maps.Keys(digests)))).Exec(context.Background())
	s.Require().NoError(err)
}

// validateAnswer is the body of a validate of id, decoded as a client reads it, with the
// connection id, the time and the duration taken out.
func (s *ConnectionToolsSuite) validateAnswer(id string) map[string]any {
	status, body := s.serverClient.call(http.MethodPost, validatePath(id), nil)
	s.Require().Equal(http.StatusOK, status)
	var answer map[string]any
	s.Require().NoError(json.Unmarshal(body, &answer))
	s.Require().Equal(id, answer["connection_id"])
	delete(answer, "connection_id")
	delete(answer, "checked_at")
	delete(answer, "duration")
	return answer
}

// listedTool is the tool called name in the connection's last validate, as GET .../tools shows it.
func (s *ConnectionToolsSuite) listedTool(id, name string) ConnectionTool {
	var tools ConnectionTools
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections/"+id+"/tools", nil, &tools))
	index := slices.IndexFunc(tools.Tools, func(tool ConnectionTool) bool { return tool.Name == name })
	s.Require().GreaterOrEqual(index, 0, name)
	return tools.Tools[index]
}
