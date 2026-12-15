//go:build integration

package api

import (
	"fmt"
	"net/http"
)

// A request that is wrong in two ways is told of the same one as before. A caller who handles that answer would be
// told another one.
func (s *SessionCreateSuite) TestTheFirstThingWrongWithARequestIsTheOneItIsToldOf() {
	call := &SessionCall{Type: "default", Id: "call-" + s.utils.uuid()}
	floor := &FloorControl{Model: new("stream/chorus-asr")}
	missing := new(s.utils.uuid())
	const callWithoutVoice = "validation failed: must not be set unless start_voice is true (body.call)"
	for _, row := range []struct {
		name    string
		request CreateSessionRequest
		status  int
		message string
	}{
		{"call before config", CreateSessionRequest{Call: call, ConfigId: missing}, http.StatusBadRequest, callWithoutVoice},
		{"call before floor control", CreateSessionRequest{Call: call, FloorControl: floor}, http.StatusBadRequest, callWithoutVoice},
		{"config before floor control", CreateSessionRequest{ConfigId: missing, FloorControl: floor}, http.StatusNotFound, fmt.Sprintf("the agent config with ID %q does not exist", *missing)},
	} {
		status, message := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", row.request)
		s.Equal(row.status, status, row.name)
		s.Equal(row.message, message, row.name)
	}
}
