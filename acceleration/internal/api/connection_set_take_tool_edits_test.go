//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/schemes/bearer"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
)

func takeToolEditsPath(id string) string {
	return "/v1/agents/connections/" + id + "/take-tool-edits"
}

// takeToolEditsBody is the request body that sets the setting to take.
func takeToolEditsBody(take bool) map[string]any {
	return map[string]any{"take_tool_edits": take}
}

// setTakeToolEdits turns the setting of id on or off as the app's backend, and returns the answer.
func (s *ConnectionToolsSuite) setTakeToolEdits(as *testClient, id string, take bool) Connection {
	var answer Connection
	s.Require().Equal(http.StatusOK, as.do(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(take), &answer))
	return answer
}

// storedTakeToolEdits is the setting as the row holds it.
func (s *ConnectionToolsSuite) storedTakeToolEdits(id string) bool {
	connection, err := s.store.ConnectorConnections.Get(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	return connection.TakeToolEdits
}

func (s *ConnectionToolsSuite) TestOnlyTheAppsBackendMaySetTakeToolEdits() {
	id := s.connection(bearer.Name)

	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true), nil)
	})
}

func (s *ConnectionToolsSuite) TestAnotherAppIsToldTheConnectionDoesNotExistWhenItSetsTakeToolEdits() {
	id := s.connection(bearer.Name)

	s.assertHiddenFromOtherApps(func(as *testClient) int {
		return as.do(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true), nil)
	})
	s.False(s.storedTakeToolEdits(id))
}

// The answer is the connection as a get shows it, and a list shows the same setting.
func (s *ConnectionToolsSuite) TestTakeToolEditsTurnsOnAndOffAndEveryReadOfTheConnectionShowsIt() {
	connector := s.connector(bearer.Name, "")
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/connections", appOwned(connector), &created))
	s.False(created.TakeToolEdits)

	on := s.setTakeToolEdits(s.serverClient, created.ID, true)

	s.True(on.TakeToolEdits)
	s.Equal(s.get(created.ID), on)
	var page ConnectionPage
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/agents/connections?connector_id="+connector, nil, &page))
	s.Require().Len(page.Items, 1)
	s.Equal(on, page.Items[0])

	off := s.setTakeToolEdits(s.serverClient, created.ID, false)

	s.False(off.TakeToolEdits)
	s.Equal(s.get(created.ID), off)
	s.False(s.storedTakeToolEdits(created.ID))
}

// The setting is a key of every connection a client reads, false until someone turns it on.
func (s *ConnectionToolsSuite) TestAConnectionShowsTakeToolEditsFalseUntilItIsTurnedOn() {
	id := s.connection(bearer.Name)

	status, body := s.serverClient.call(http.MethodGet, "/v1/agents/connections/"+id, nil)

	s.Require().Equal(http.StatusOK, status)
	var read map[string]any
	s.Require().NoError(json.Unmarshal(body, &read))
	s.Equal(false, read["take_tool_edits"])
}

func (s *ConnectionToolsSuite) TestTakeToolEditsSetTwiceAnswersAsTheFirstTime() {
	id := s.connection(bearer.Name)

	first := s.setTakeToolEdits(s.serverClient, id, true)
	s.Equal(first, s.setTakeToolEdits(s.serverClient, id, true))
	off := s.setTakeToolEdits(s.serverClient, id, false)
	s.Equal(off, s.setTakeToolEdits(s.serverClient, id, false))
	s.Empty(s.takenEdits(id))
}

// A user's connection is reached only by the backend acting for that user, as every other
// connection operation does.
func (s *ConnectionToolsSuite) TestAUsersConnectionSetsTakeToolEditsOnlyFromTheBackendActingForTheUser() {
	owner, other := s.data.createUser(), s.data.createUser()
	var created Connection
	s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(owner).do(http.MethodPost, "/v1/agents/connections",
		userOwned(s.connector(bearer.Name, ""), owner), &created))
	sent := takeToolEditsBody(true)

	s.Equal(http.StatusNotFound, s.serverClient.actingFor(other).do(http.MethodPut, takeToolEditsPath(created.ID), sent, nil))
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodPut, takeToolEditsPath(created.ID), sent, nil))
	status, body := owner.call(http.MethodPut, takeToolEditsPath(created.ID), sent)
	s.Equal(http.StatusForbidden, status, string(body))
	var refused ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &refused))
	s.Equal("server_side_only", refused.Error.Code)
	s.False(s.storedTakeToolEdits(created.ID))

	s.True(s.setTakeToolEdits(s.serverClient.actingFor(owner), created.ID, true).TakeToolEdits)
	s.True(s.storedTakeToolEdits(created.ID))
}

// A built-in connector's edits are never taken, so the setting is refused there and the row keeps false.
func (s *ConnectionToolsSuite) TestABuiltInConnectionRefusesTakeToolEdits() {
	connector := s.builtin(bearer.Name, 1, "")
	id := s.connectionTo(connector)

	for _, take := range []bool{true, false} {
		status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(take))

		s.Equal(http.StatusBadRequest, status, string(body))
		var answered ErrorResponse
		s.Require().NoError(json.Unmarshal(body, &answered))
		s.Equal("validation_failed", answered.Error.Code)
		s.Equal(`validation failed: the built-in connector with ID "`+connector+`" does not take tool edits (body.take_tool_edits)`,
			answered.Error.Message)
		s.Equal(map[string]string{"take_tool_edits": `the built-in connector with ID "` + connector + `" does not take tool edits`},
			answered.Error.ExceptionFields)
	}
	s.False(s.storedTakeToolEdits(id))
}

func (s *ConnectionToolsSuite) TestTakeToolEditsOfAnUnknownConnectionIsNotFound() {
	id := s.utils.uuid()

	status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))

	s.Equal(http.StatusNotFound, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("not_found", answered.Error.Code)
	s.Equal(`the connection with ID "`+id+`" does not exist`, answered.Error.Message)
}

func (s *ConnectionToolsSuite) TestA404CutsALongConnectionID() {
	id := strings.Repeat("x", quote.Limit+50)

	status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))

	s.Equal(http.StatusNotFound, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal(`the connection with ID "`+id[:quote.Limit]+`" does not exist`, answered.Error.Message)
}

func (s *ConnectionToolsSuite) TestTakeToolEditsMustBeInTheBody() {
	id := s.connection(bearer.Name)

	status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), map[string]any{})

	s.Equal(http.StatusBadRequest, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("validation_failed", answered.Error.Code)
	s.Contains(answered.Error.ExceptionFields, "take_tool_edits")
	s.False(s.storedTakeToolEdits(id))
}

// End to end: with the setting turned on through the API a validate takes a changed tool, and
// with it turned off again a validate pauses the next change, as on base.
func (s *ConnectionToolsSuite) TestAValidateTakesEditsOnlyWhileTheAPIHasTakeToolEditsOn() {
	id := s.connected(bearer.Name)
	s.validate(id)
	echo := s.listedTool(id, "echo")
	s.pin(id, map[string]string{"echo": pinnedBefore})
	s.setTakeToolEdits(s.serverClient, id, true)

	s.Equal(nothingChanged, s.validateAnswer(id))
	s.Equal(echo.SchemaDigest, s.pins(id)["echo"])
	s.Len(s.takenEdits(id), 1)

	s.setTakeToolEdits(s.serverClient, id, false)
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE connector_tool_pins SET schema_digest = ? WHERE connection_id = ? AND tool_name = 'echo'", pinnedBefore, id)
	s.Require().NoError(err)
	answer := s.validateAnswer(id)

	s.Equal("needs_reapproval", answer["status"])
	s.Equal([]any{"echo"}, answer["changed_tools"])
	s.Equal(pinnedBefore, s.pins(id)["echo"])
	s.Len(s.takenEdits(id), 1)
}

// A delete that lands after the connection was read and before the setting is written is a 404, as
// a connection deleted before the request is.
func (s *ConnectionToolsSuite) TestAConnectionDeletedDuringASetOfTakeToolEditsIsNotFound() {
	id := s.connection(bearer.Name)
	s.between.step.Store(&queryStep{marker: "updated_at = CASE WHEN cc.take_tool_edits", run: func() {
		s.NoError(s.store.ConnectorConnections.Delete(context.Background(), s.customerID(), id))
	}})
	s.T().Cleanup(func() { s.between.step.Store(nil) })

	status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))

	s.Equal(http.StatusNotFound, status, string(body))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(body, &answered))
	s.Equal("not_found", answered.Error.Code)
	s.Equal(`the connection with ID "`+id+`" does not exist`, answered.Error.Message)
	gone, err := s.store.ConnectorConnections.GetAny(context.Background(), s.customerID(), id)
	s.Require().NoError(err)
	s.False(gone.TakeToolEdits)
}

// A store failure on the write is a 500, and the row keeps its value.
func (s *ConnectionToolsSuite) TestAStoreFailureOnASetOfTakeToolEditsIsAServerError() {
	id := s.connection(bearer.Name)
	s.failQueries("updated_at = CASE WHEN cc.take_tool_edits")

	response := s.serverClient.raw(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)

	s.Equal(http.StatusInternalServerError, response.StatusCode, string(body))
	s.Contains(string(body), `"code":"internal_error"`)
	s.False(s.storedTakeToolEdits(id))
	requestID := response.Header.Get(RequestIDHeader)
	served := func() string { return lineWith(s.logged, `msg="served a request"`, " request_id="+requestID) }
	s.Require().Eventually(func() bool { return served() != "" }, 5*time.Second, 20*time.Millisecond)
	s.Contains(served(), "set connector connection take_tool_edits", "the log keeps the cause of the failed write")
}

// An operator who filters the access log by connector finds a setting change, as they find
// every other operation on a connection.
func (s *ConnectionToolsSuite) TestTheAccessLineOfASetOfTakeToolEditsNamesTheConnector() {
	connector := s.connector(bearer.Name, "")
	id := s.connectionTo(connector)

	response := s.serverClient.raw(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))

	s.Require().Equal(http.StatusOK, response.StatusCode)
	requestID := response.Header.Get(RequestIDHeader)
	served := func() string { return lineWith(s.logged, `msg="served a request"`, " request_id="+requestID) }
	s.Require().Eventually(func() bool { return served() != "" }, 5*time.Second, 20*time.Millisecond)
	s.Contains(served(), " connector="+connector+" ")
}

// A store failure on the read of the connection is a 500 too, and the row keeps its value. It
// catches a failed read that goes on with an empty connection.
func (s *ConnectionToolsSuite) TestAStoreFailureOnTheReadOfASetOfTakeToolEditsIsAServerError() {
	id := s.connection(bearer.Name)
	s.failQueries(`"connector_connections" AS "cc" WHERE (customer_id =`)

	status, body := s.serverClient.call(http.MethodPut, takeToolEditsPath(id), takeToolEditsBody(true))

	s.Equal(http.StatusInternalServerError, status, string(body))
	s.Contains(string(body), `"code":"internal_error"`)
	var stored bool
	s.Require().NoError(s.store.GlobalDB().NewRaw("SELECT take_tool_edits FROM connector_connections WHERE id = ?", id).Scan(context.Background(), &stored))
	s.False(stored)
}
