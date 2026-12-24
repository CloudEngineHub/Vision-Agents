package api

import (
	"context"
	"net/http"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/danielgtaylor/huma/v2"
)

type stopSessionRequest struct {
	ID string `path:"id" doc:"The ID of the session."`
}

func (s *Server) registerSessionStop(route *apirouting.Router) {
	route.Post("/agents/sessions/{id}/stop", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   permission.StopSession,
		Summary:       "Stop a session",
		DefaultStatus: http.StatusNoContent,
		Description: "Stops the session. If the agent is on a call, it leaves the call. The records of the session do not change, " +
			"except that the session is marked as ended. A session that is listed as live but that no server runs any more " +
			"is marked as ended too. " +
			"You can still get, rename and fork the session. The router does not delete the memories of the session. " +
			"The next conversation can use them. " +
			"To remove them, delete the session. A client device can call it.",
		Responses:  map[string]*huma.Response{"204": {Description: "The session stopped"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.stopSession))
}

// stopSession ends one of the caller's running sessions, keeping everything it recorded.
func (s *Server) stopSession(ctx context.Context, request *stopSessionRequest) (*struct{}, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}
	owner := OwnerFrom(ctx)
	if _, held := s.sessions.Get(request.ID, owner); !held {
		// Nothing holds it here, and a router that does was sent this request instead
		// (onOwningNode). A row that still says it runs is all that is left of it: ending the
		// row is what stopping it means now, so the list, a read and a stop agree.
		ended, err := s.sessions.CloseRow(ctx, request.ID, owner)
		if err != nil {
			return nil, err
		}
		if !ended {
			return nil, sessionNotFound(request.ID)
		}
		return nil, nil
	}
	if _, failure := s.session(ctx, request.ID); failure != nil {
		return nil, failure
	}
	stopped, err := s.sessions.Close(request.ID, owner)
	if err != nil {
		return nil, err
	}
	if !stopped {
		return nil, sessionNotFound(request.ID)
	}
	return nil, nil
}
