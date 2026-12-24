//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/fakeprovider"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// A custom connection that takes its server's tool edits runs on ConnectionToolsSuite: the fake
// lists echo and fail, and a test turns the setting on in the row, since no operation sets it yet.

// nothingChanged is the validate answer of a connection whose pins match the tools that the fake lists.
var nothingChanged = map[string]any{"status": "connected", "tools_digest": baseToolsDigest}

// editedCopy is the description of the second copy of a tool that a server lists twice with other text.
const editedCopy = "another description"

// approveFail moves fail's pin to the digest given first, as an approve of fail does.
const approveFail = "UPDATE connector_tool_pins SET schema_digest = ? WHERE connection_id = ? AND tool_name = 'fail'"

// TestAConnectionThatTakesToolEditsPinsTheChangedToolsAndAnswersConnected: echo's pin kept its text,
// so its audit row shows the text before and after. fail's pin kept none, so its row shows only
// the old digest.
func (s *ConnectionToolsSuite) TestAConnectionThatTakesToolEditsPinsTheChangedToolsAndAnswersConnected() {
	id := s.connected(bearer.Name)
	s.validate(id)
	echo, fail := s.listedTool(id, "echo"), s.listedTool(id, "fail")
	oldSchema := map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		"echo": {SchemaDigest: "pinned-echo", Description: "Repeats the text.", InputSchema: oldSchema},
	})
	s.Require().NoError(err)
	s.pinKeepingNothing(id, map[string]string{"fail": "pinned-fail"})
	s.takeToolEdits(id)
	before := time.Now()

	answer := s.validateAnswer(id)

	s.Equal(nothingChanged, answer)
	s.Equal(map[string]string{"echo": echo.SchemaDigest, "fail": fail.SchemaDigest}, s.pins(id))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	created, err := time.Parse(time.RFC3339Nano, events[0]["created_at"].(string))
	s.Require().NoError(err)
	s.WithinRange(created, before.Add(-time.Second), time.Now().Add(time.Second))
	s.NotContains(events[0], "credential")
	s.Equal([]any{
		map[string]any{"name": "echo", "schema_digest": echo.SchemaDigest, "previous_schema_digest": "pinned-echo",
			"previous": map[string]any{"description": "Repeats the text.", "input_schema": oldSchema, "schema_digest": "pinned-echo"},
			"taken":    map[string]any{"description": echo.Description, "input_schema": echo.InputSchema, "schema_digest": echo.SchemaDigest}},
		map[string]any{"name": "fail", "schema_digest": fail.SchemaDigest, "previous_schema_digest": "pinned-fail",
			"taken": map[string]any{"description": fail.Description, "input_schema": fail.InputSchema, "schema_digest": fail.SchemaDigest}},
	}, events[0]["tools"])
}

// TestAConnectionThatTakesToolEditsWritesNothingWhenNothingChanged: the pins already match.
func (s *ConnectionToolsSuite) TestAConnectionThatTakesToolEditsWritesNothingWhenNothingChanged() {
	id := s.connected(bearer.Name)
	s.validate(id)
	s.pin(id, s.listedDigests(id))
	s.takeToolEdits(id)
	pinnedAt := s.pinnedAt(id)

	answer := s.validateAnswer(id)

	s.Equal(nothingChanged, answer)
	s.Equal(pinnedAt, s.pinnedAt(id))
	s.Empty(s.takenEdits(id))
}

// TestAConnectionThatTakesToolEditsTakesTheInstructionsWithTheirText: the instructions are a tool named
// (instructions) in the audit row, and description holds their text.
func (s *ConnectionToolsSuite) TestAConnectionThatTakesToolEditsTakesTheInstructionsWithTheirText() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		core.InstructionsPin: {SchemaDigest: core.InstructionsDigest(datesAreUTC), Description: datesAreUTC},
	})
	s.Require().NoError(err)
	s.takeToolEdits(id)

	answer := s.validateAnswer(id)

	s.Equal(nothingChanged, answer)
	listed := core.InstructionsDigest(instructionsToQuoteIDs)
	s.Equal(map[string]string{core.InstructionsPin: listed}, s.pins(id))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal([]any{map[string]any{"name": core.InstructionsPin, "schema_digest": listed,
		"previous_schema_digest": core.InstructionsDigest(datesAreUTC),
		"previous":               map[string]any{"description": datesAreUTC, "schema_digest": core.InstructionsDigest(datesAreUTC)},
		"taken":                  map[string]any{"description": instructionsToQuoteIDs, "schema_digest": listed},
	}}, events[0]["tools"])
}

// TestAValidateTakesChangedToolsAndChangedInstructionsInOneAuditRow: one validate, one row, with the
// instructions and each tool it took.
func (s *ConnectionToolsSuite) TestAValidateTakesChangedToolsAndChangedInstructionsInOneAuditRow() {
	s.provider.InstructMCP(instructionsToQuoteIDs)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	s.pinDefinitions(id)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		core.InstructionsPin: {SchemaDigest: core.InstructionsDigest(datesAreUTC), Description: datesAreUTC},
	})
	s.Require().NoError(err)
	s.takeToolEdits(id)

	s.Equal(nothingChanged, s.validateAnswer(id))

	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal([]string{core.InstructionsPin, "echo", "fail"}, auditToolNames(events[0]))
}

// TestAnEditToInstructionsOfTheCapIsRecordedWithItsText: instructions of 65536 bytes keep their text
// in the audit row, as the old text does.
func (s *ConnectionToolsSuite) TestAnEditToInstructionsOfTheCapIsRecordedWithItsText() {
	long := strings.Repeat("a", 65536)

	tools := s.takenInstructions(long)

	s.Equal(map[string]any{"description": long, "schema_digest": core.InstructionsDigest(long)}, tools[0]["taken"])
	s.Equal(map[string]any{"description": datesAreUTC, "schema_digest": core.InstructionsDigest(datesAreUTC)}, tools[0]["previous"])
}

// TestAnEditToInstructionsOverTheCapIsRecordedWithoutText: 65537 bytes leave the text out of the audit
// row, the old text with it, and the row keeps the name and both digests.
func (s *ConnectionToolsSuite) TestAnEditToInstructionsOverTheCapIsRecordedWithoutText() {
	long := strings.Repeat("a", 65537)

	tools := s.takenInstructions(long)

	s.Equal([]map[string]any{{"name": core.InstructionsPin, "schema_digest": core.InstructionsDigest(long),
		"previous_schema_digest": core.InstructionsDigest(datesAreUTC)}}, tools)
}

// takenInstructions pins a connection at the instructions datesAreUTC, has it take the edit to text,
// and returns the tools of its audit row as a client decodes them.
func (s *ConnectionToolsSuite) takenInstructions(text string) []map[string]any {
	s.provider.InstructMCP(text)
	s.T().Cleanup(func() { s.provider.InstructMCP("") })
	id := s.connected(bearer.Name)
	_, err := s.store.ConnectorToolPins.Pin(context.Background(), id, s.connectedAt(id), map[string]store.PinnedDefinition{
		core.InstructionsPin: {SchemaDigest: core.InstructionsDigest(datesAreUTC), Description: datesAreUTC},
	})
	s.Require().NoError(err)
	s.takeToolEdits(id)
	s.Equal(nothingChanged, s.validateAnswer(id))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	var tools []map[string]any
	for _, tool := range events[0]["tools"].([]any) {
		tools = append(tools, tool.(map[string]any))
	}
	return tools
}

// TestWithoutTakingToolEditsOrAtABuiltInAValidateAnswersAsOnBase is the control: with the setting
// off, or on a built-in connection that ignores it, a validate gives the answer it gave before.
func (s *ConnectionToolsSuite) TestWithoutTakingToolEditsOrAtABuiltInAValidateAnswersAsOnBase() {
	custom := s.connected(bearer.Name)
	s.pin(custom, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	builtIn := s.builtInConnected()
	s.pin(builtIn, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(builtIn)

	customAnswer, builtInAnswer := s.validateAnswer(custom), s.validateAnswer(builtIn)

	delete(customAnswer, "tool_changes")
	s.Equal(map[string]any{"changed_tools": []any{"echo", "fail"}, "code": "connector_tool_schema_changed",
		"error":  `the provider changed the pinned tools or instructions "echo", "fail": approve them with POST /v1/agents/connections/{id}/tools/approve`,
		"status": "needs_reapproval", "tools_digest": baseToolsDigest}, customAnswer)
	delete(builtInAnswer, "tool_changes")
	s.Equal(map[string]any{"changed_tools": []any{"echo"}, "code": "connector_tool_schema_changed",
		"error":  `the provider changed the pinned tools or instructions "echo": approve them with POST /v1/agents/connections/{id}/tools/approve`,
		"status": "needs_reapproval", "tools_digest": baseToolsDigest}, builtInAnswer)
	s.Equal(map[string]string{"echo": pinnedBefore, "fail": pinnedBefore}, s.pins(custom))
	s.Equal(map[string]string{"echo": pinnedBefore}, s.pins(builtIn))
	s.Empty(s.takenEdits(custom))
	s.Empty(s.takenEdits(builtIn))
}

// TestAFailedToolEditWriteIsAnInternalErrorAndPinsNothing: the pins and the audit row are one
// transaction, so a failed audit insert leaves the pins as they were.
func (s *ConnectionToolsSuite) TestAFailedToolEditWriteIsAnInternalErrorAndPinsNothing() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)
	s.failQueries(`INSERT INTO "connector_audit"`)

	status, body := s.serverClient.call(http.MethodPost, validatePath(id), nil)

	s.Equal(http.StatusInternalServerError, status, string(body))
	var failure struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	s.Require().NoError(json.Unmarshal(body, &failure))
	s.Equal("internal_error", failure.Error.Code)
	s.NotContains(string(body), "connector_audit")
	s.Equal(map[string]string{"echo": pinnedBefore}, s.pins(id))
	s.Empty(s.takenEdits(id))
}

// TestAToolEditThatLosesToAnApproveTakesWhatIsStillChanged: an approve moves fail's pin while the
// take waits on it. The take writes nothing, reads the pins again and takes echo alone.
func (s *ConnectionToolsSuite) TestAToolEditThatLosesToAnApproveTakesWhatIsStillChanged() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.validate(id)
	listed := s.listedDigests(id)
	s.takeToolEdits(id)

	status, body := s.racedTake(id, "fail", approveFail,
		listed["fail"], id)

	s.Require().Equal(http.StatusOK, status, string(body))
	s.Equal(nothingChanged, s.answerOf(id, body))
	s.Equal(listed, s.pins(id))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal([]string{"echo"}, auditToolNames(events[0]))
}

// TestAToolEditDuringAReconnectMovesNoPin: a consent moves the connection to a new grant while the
// take waits, and a session of that grant pins echo. The take reads the pins of the grant it
// started on, so it loses twice, moves no pin and writes no audit row. This validate answers
// needs_reapproval for fail, and the next one answers connected.
func (s *ConnectionToolsSuite) TestAToolEditDuringAReconnectMovesNoPin() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.validate(id)
	listed := s.listedDigests(id)
	s.takeToolEdits(id)
	commit := s.holdPin(id, "echo")
	done := s.startValidate(id)
	s.awaitLockWait(takeStatement, id)
	moved := make(chan error, 1)
	go func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET connected_at = connected_at + interval '1 hour' WHERE id = ?", id)
		moved <- err
	}()
	s.awaitLockWait("SET connected_at = connected_at + interval", id)
	commit("UPDATE connector_tool_pins SET schema_digest = ?, connected_at = connected_at + interval '1 hour' "+
		"WHERE connection_id = ? AND tool_name = 'echo'", listed["echo"], id)
	s.Require().NoError(<-moved)

	got := <-done

	s.Require().Equal(http.StatusOK, got.status, string(got.body))
	answer := s.answerOf(id, got.body)
	s.Equal("needs_reapproval", answer["status"])
	s.Equal([]any{"fail"}, answer["changed_tools"])
	s.Equal(map[string]string{"echo": listed["echo"]}, s.pins(id))
	s.Empty(s.takenEdits(id))
	s.Equal(nothingChanged, s.validateAnswer(id))
}

// TestAFailedReadAfterALostToolEditIsAnInternalError: the take loses to an approve of fail, and the
// read of the pins after it fails.
func (s *ConnectionToolsSuite) TestAFailedReadAfterALostToolEditIsAnInternalError() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.validate(id)
	listed := s.listedDigests(id)
	s.takeToolEdits(id)
	s.failQueriesAfter(`FROM "connector_tool_pins" AS "ctp"`, 1, 1)

	status, body := s.racedTake(id, "fail", approveFail,
		listed["fail"], id)

	s.Equal(http.StatusInternalServerError, status, string(body))
	s.Contains(string(body), `"code":"internal_error"`)
	s.Equal(map[string]string{"echo": pinnedBefore, "fail": listed["fail"]}, s.pins(id))
	s.Empty(s.takenEdits(id))
}

// TestAConnectionDeletedDuringAToolEditIsNotFound: the take loses to an approve of fail, and a delete
// of the connection waits for that attempt and lands before the next one.
func (s *ConnectionToolsSuite) TestAConnectionDeletedDuringAToolEditIsNotFound() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.validate(id)
	listed := s.listedDigests(id)
	s.takeToolEdits(id)
	commit := s.holdPin(id, "fail")
	done := s.startValidate(id)
	s.awaitLockWait(takeStatement, id)
	deleted := make(chan error, 1)
	go func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET deleted_at = now() WHERE id = ?", id)
		deleted <- err
	}()
	s.awaitLockWait("SET deleted_at = now()", id)

	commit(approveFail, listed["fail"], id)

	s.Require().NoError(<-deleted)
	got := <-done
	s.Equal(http.StatusNotFound, got.status, string(got.body))
	s.Contains(string(got.body), `"code":"not_found"`)
	s.Empty(s.takenEdits(id))
}

// TestTwoValidatesThatTakeTheSameToolEditRecordItOnce: the second validate runs whole while the first
// is listing the tools. The first then reads the pins the second moved and takes nothing.
func (s *ConnectionToolsSuite) TestTwoValidatesThatTakeTheSameToolEditRecordItOnce() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)
	var started atomic.Bool
	var secondStatus int
	var secondBody []byte
	s.afterList = func() {
		if started.CompareAndSwap(false, true) {
			secondStatus, secondBody = s.serverClient.call(http.MethodPost, validatePath(id), nil)
		}
	}
	defer func() { s.afterList = nil }()

	first := s.validateAnswer(id)

	s.Equal(nothingChanged, first)
	s.Require().Equal(http.StatusOK, secondStatus, string(secondBody))
	var second map[string]any
	s.Require().NoError(json.Unmarshal(secondBody, &second))
	s.Equal(validationConnected, second["status"])
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal([]string{"echo"}, auditToolNames(events[0]))
}

// TestAServerThatListsAToolTwiceHasItTakenOnce: the pin move writes one pin for a name, so a name
// the server lists twice is taken once, and the validate answers connected.
func (s *ConnectionToolsSuite) TestAServerThatListsAToolTwiceHasItTakenOnce() {
	id := s.connectionTo(s.connectorAt(s.mcpListingFirstToolTwice("")))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)

	status, body := s.serverClient.call(http.MethodPost, validatePath(id), nil)

	s.Require().Equal(http.StatusOK, status, string(body))
	s.Equal(validationConnected, s.answerOf(id, body)["status"])
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal([]string{"echo"}, auditToolNames(events[0]))
}

// TestAServerThatListsAToolTwiceWithOtherTextIsTakenOnce: the copy listed last is taken, and the
// next validate finds it pinned already, so it writes no pin and no audit row.
func (s *ConnectionToolsSuite) TestAServerThatListsAToolTwiceWithOtherTextIsTakenOnce() {
	id := s.connectionTo(s.connectorAt(s.mcpListingFirstToolTwice(editedCopy)))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)
	s.Equal(validationConnected, s.validateAnswer(id)["status"])
	pinnedAt := s.pinnedAt(id)

	second := s.validateAnswer(id)

	s.Equal(validationConnected, second["status"])
	s.Equal(pinnedAt, s.pinnedAt(id))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	taken := events[0]["tools"].([]any)[0].(map[string]any)["taken"].(map[string]any)
	s.Equal(editedCopy, taken["description"])
}

// TestAToolListedTwiceWithOtherTextDoesNotHideAnotherTakenEdit: a name that is pinned already is
// left out of the take, and the other changed tool is still taken, at its own audit row.
func (s *ConnectionToolsSuite) TestAToolListedTwiceWithOtherTextDoesNotHideAnotherTakenEdit() {
	id := s.connectionTo(s.connectorAt(s.mcpListingFirstToolTwice(editedCopy)))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.takeToolEdits(id)
	s.Equal(validationConnected, s.validateAnswer(id)["status"])
	_, err := s.store.GlobalDB().ExecContext(context.Background(), approveFail, pinnedBefore, id)
	s.Require().NoError(err)

	s.Equal(validationConnected, s.validateAnswer(id)["status"])

	events := s.takenEdits(id)
	s.Require().Len(events, 2)
	names := [][]string{auditToolNames(events[0]), auditToolNames(events[1])}
	s.ElementsMatch([][]string{{"echo", "fail"}, {"fail"}}, names)
}

// TestAServerThatListsAToolTwiceIsAnsweredAsOnBaseWithoutTheSetting is the control: with the setting
// off, a validate lists the name twice in changed_tools and pins nothing, as it did before.
func (s *ConnectionToolsSuite) TestAServerThatListsAToolTwiceIsAnsweredAsOnBaseWithoutTheSetting() {
	id := s.connectionTo(s.connectorAt(s.mcpListingFirstToolTwice("")))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore})

	status, body := s.serverClient.call(http.MethodPost, validatePath(id), nil)

	s.Require().Equal(http.StatusOK, status, string(body))
	answer := s.answerOf(id, body)
	s.Equal("needs_reapproval", answer["status"])
	s.Equal([]any{"echo", "echo"}, answer["changed_tools"])
	s.Equal(map[string]string{"echo": pinnedBefore}, s.pins(id))
	s.Empty(s.takenEdits(id))
}

// mcpListingFirstToolTwice is an MCP endpoint in front of the fake's that lists the first tool
// of tools/list twice, as a custom server can. The second copy has the description given in
// copyDescription, or the first copy's when that is "".
func (s *ConnectionToolsSuite) mcpListingFirstToolTwice(copyDescription string) string {
	target, err := url.Parse(s.provider.URL)
	s.Require().NoError(err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = s.provider.Client().Transport
	proxy.ModifyResponse = func(response *http.Response) error {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		var message struct {
			Result struct {
				Tools []json.RawMessage `json:"tools"`
			} `json:"result"`
		}
		var raw map[string]any
		if json.Unmarshal(body, &message) == nil && len(message.Result.Tools) > 0 && json.Unmarshal(body, &raw) == nil {
			listed := raw["result"].(map[string]any)["tools"].([]any)
			copied := maps.Clone(listed[0].(map[string]any))
			if copyDescription != "" {
				copied["description"] = copyDescription
			}
			raw["result"].(map[string]any)["tools"] = append(listed, copied)
			body, err = json.Marshal(raw)
			if err != nil {
				return err
			}
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		response.ContentLength = int64(len(body))
		response.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	server := httptest.NewTLSServer(proxy)
	s.T().Cleanup(server.Close)
	return server.URL + fakeprovider.PathMCP
}

// TestATakeThatLosesTwiceAnswersAgainstThePinsAsTheyAreNow: the take loses to a move of echo's pin,
// reads the pins again, and loses to a second move. It stops there, writes no audit row, and the
// validate answers needs_reapproval for echo against the pin as it is now.
func (s *ConnectionToolsSuite) TestATakeThatLosesTwiceAnswersAgainstThePinsAsTheyAreNow() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.validate(id)
	listed := s.listedDigests(id)
	_, err := s.store.GlobalDB().ExecContext(context.Background(), approveFail, listed["fail"], id)
	s.Require().NoError(err)
	s.takeToolEdits(id)
	commit := s.holdPin(id, "echo")
	done := s.startValidate(id)
	s.awaitLockWait(takeStatement, id)
	ctx := context.Background()
	held, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = held.Rollback() })
	locked := make(chan error, 1)
	go func() {
		_, err := held.ExecContext(ctx, "SELECT 1 FROM connector_connections WHERE id = ? FOR UPDATE", id)
		locked <- err
	}()
	s.awaitLockWait("FROM connector_connections WHERE id =", id)
	commit("UPDATE connector_tool_pins SET schema_digest = 'moved-once' WHERE connection_id = ? AND tool_name = 'echo'", id)
	s.Require().NoError(<-locked)
	s.awaitLockWait("FOR SHARE", id)
	_, err = held.ExecContext(ctx, "UPDATE connector_tool_pins SET schema_digest = 'moved-twice' WHERE connection_id = ? AND tool_name = 'echo'", id)
	s.Require().NoError(err)
	s.Require().NoError(held.Commit())

	got := <-done

	s.Require().Equal(http.StatusOK, got.status, string(got.body))
	answer := s.answerOf(id, got.body)
	s.Equal("needs_reapproval", answer["status"])
	s.Equal([]any{"echo"}, answer["changed_tools"])
	s.Equal(map[string]string{"echo": "moved-twice", "fail": listed["fail"]}, s.pins(id))
	s.Empty(s.takenEdits(id))
}

// TestATakenToolEditKeepsTheRequestIDOfItsValidate: the audit row names the request that took the edit.
func (s *ConnectionToolsSuite) TestATakenToolEditKeepsTheRequestIDOfItsValidate() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)
	request := s.utils.uuid()

	status, body := s.serverClient.withRequestID(request).call(http.MethodPost, validatePath(id), nil)

	s.Require().Equal(http.StatusOK, status, string(body))
	events := s.takenEdits(id)
	s.Require().Len(events, 1)
	s.Equal(request, events[0]["request_id"])
}

// TestAToolEditIsNotTakenWhenTheSettingIsTurnedOffAfterTheRead: the app turns the setting off after
// the validate read the pins, so the take reads it off in the row it locks. The validate answers as
// with the setting off.
func (s *ConnectionToolsSuite) TestAToolEditIsNotTakenWhenTheSettingIsTurnedOffAfterTheRead() {
	id := s.connected(bearer.Name)
	s.pin(id, map[string]string{"echo": pinnedBefore, "fail": pinnedBefore})
	s.takeToolEdits(id)
	turnedOff := make(chan error, 1)
	// A second attempt at the take would fail on its read of the row, and the validate with it.
	s.failQueriesAfter("FOR SHARE", 1, 1)
	s.hangUpAfterQuery(`FROM "connector_tool_pins" AS "ctp"`, func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET take_tool_edits = false WHERE id = ?", id)
		turnedOff <- err
	})

	answer := s.validateAnswer(id)

	s.Require().NoError(<-turnedOff)
	s.Equal("needs_reapproval", answer["status"])
	s.Equal([]any{"echo", "fail"}, answer["changed_tools"])
	s.Equal(map[string]string{"echo": pinnedBefore, "fail": pinnedBefore}, s.pins(id))
	s.Empty(s.takenEdits(id))
}

// TestAToolListedTwiceKeepsItsNameTwiceWhenTheSettingIsTurnedOffAfterTheRead: the take reads the
// setting off, so the answer is the one with the setting off, with the name twice in both lists.
func (s *ConnectionToolsSuite) TestAToolListedTwiceKeepsItsNameTwiceWhenTheSettingIsTurnedOffAfterTheRead() {
	id := s.connectionTo(s.connectorAt(s.mcpListingFirstToolTwice("")))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/agents/connections/"+id+"/credentials", s.bearerToken(1, s.token), nil))
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.takeToolEdits(id)
	turnedOff := make(chan error, 1)
	s.hangUpAfterQuery(`FROM "connector_tool_pins" AS "ctp"`, func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_connections SET take_tool_edits = false WHERE id = ?", id)
		turnedOff <- err
	})

	answer := s.validateAnswer(id)

	s.Require().NoError(<-turnedOff)
	s.Equal([]any{"echo", "echo"}, answer["changed_tools"])
	changes := answer["tool_changes"].([]any)
	s.Require().Len(changes, 2)
	for _, change := range changes {
		s.Equal("echo", change.(map[string]any)["name"])
	}
}

// TestALockWaitOnAnotherRowDoesNotEndTheWaitForThisOne: a statement waits on the row of one
// connection, and the wait for the row of another connection does not see it.
func (s *ConnectionToolsSuite) TestALockWaitOnAnotherRowDoesNotEndTheWaitForThisOne() {
	waited, other := s.connected(bearer.Name), s.connected(bearer.Name)
	s.pin(waited, map[string]string{"echo": pinnedBefore})
	commit := s.holdPin(waited, "echo")
	done := make(chan error, 1)
	go func() {
		_, err := s.store.GlobalDB().ExecContext(context.Background(),
			"UPDATE connector_tool_pins SET schema_digest = schema_digest WHERE connection_id = ? AND tool_name = 'echo'", waited)
		done <- err
	}()
	s.awaitLockWait("UPDATE connector_tool_pins", waited)

	s.False(s.lockWaiting("UPDATE connector_tool_pins", other))

	commit("SELECT 1")
	s.Require().NoError(<-done)
}

// takeToolEdits turns the setting on in the connection's row.
func (s *ConnectionToolsSuite) takeToolEdits(id string) {
	_, err := s.store.GlobalDB().NewUpdate().Table("connector_connections").Set("take_tool_edits = true").
		Where("id = ?", id).Exec(context.Background())
	s.Require().NoError(err)
}

// takenEdits are the connection's tool_edit_taken rows in GET /v1/agents/connector-audit, as a
// client decodes them.
func (s *ConnectionToolsSuite) takenEdits(id string) []map[string]any {
	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/connector-audit?connection_id="+id, nil)
	s.Require().Equal(http.StatusOK, status, string(body))
	var page struct {
		Items []map[string]any `json:"items"`
	}
	s.Require().NoError(json.Unmarshal(body, &page))
	var taken []map[string]any
	for _, event := range page.Items {
		if event["action"] == store.AuditToolEditTaken {
			taken = append(taken, event)
		}
	}
	return taken
}

// auditToolNames are the names of the tools of an audit row, in its order.
func auditToolNames(event map[string]any) []string {
	var names []string
	for _, tool := range event["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

// pinnedAt is when each of the connection's pins was last written.
func (s *ConnectionToolsSuite) pinnedAt(id string) map[string]time.Time {
	pins, err := s.store.ConnectorToolPins.SelectPins(context.Background(), id, s.connectedAt(id))
	s.Require().NoError(err)
	written := map[string]time.Time{}
	for name, pin := range pins {
		written[name] = pin.PinnedAt
	}
	return written
}

// racedTake validates while the test holds tool's pin row, then commits the change, so it lands
// between the take's read and its write. It returns the status and body of the validate.
func (s *ConnectionToolsSuite) racedTake(id, tool, change string, args ...any) (int, []byte) {
	commit := s.holdPin(id, tool)
	done := s.startValidate(id)
	s.awaitLockWait(takeStatement, id)
	commit(change, args...)
	got := <-done
	return got.status, got.body
}

// takeStatement is the start of the statement that moves pins, as Postgres shows it while it waits.
const takeStatement = "INSERT INTO connector_tool_pins AS ctp"

// validated is the status and the body of a validate.
type validated struct {
	status int
	body   []byte
}

// validatePath is the path of a validate of connection id.
func validatePath(id string) string {
	return "/v1/agents/connections/" + id + "/validate"
}

// startValidate validates the connection in the background.
func (s *ConnectionToolsSuite) startValidate(id string) <-chan validated {
	done := make(chan validated, 1)
	go func() {
		status, body := s.serverClient.call(http.MethodPost, validatePath(id), nil)
		done <- validated{status, body}
	}()
	return done
}

// holdPin locks the pin row of tool in a transaction. The returned function makes the change in
// that transaction and commits it.
func (s *ConnectionToolsSuite) holdPin(id, tool string) func(change string, args ...any) {
	ctx := context.Background()
	tx, err := s.store.GlobalDB().BeginTx(ctx, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.ExecContext(ctx, "SELECT 1 FROM connector_tool_pins WHERE connection_id = ? AND tool_name = ? FOR UPDATE", id, tool)
	s.Require().NoError(err)
	return func(change string, args ...any) {
		_, err := tx.ExecContext(ctx, change, args...)
		s.Require().NoError(err)
		s.Require().NoError(tx.Commit())
	}
}

// answerOf is a validate's body, decoded as a client reads it, with the connection id, the time
// and the duration taken out, as validateAnswer gives it.
func (s *ConnectionToolsSuite) answerOf(id string, body []byte) map[string]any {
	var answer map[string]any
	s.Require().NoError(json.Unmarshal(body, &answer))
	s.Require().Equal(id, answer["connection_id"])
	delete(answer, "connection_id")
	delete(answer, "checked_at")
	delete(answer, "duration")
	return answer
}
