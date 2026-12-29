package api

import (
	"context"
	"errors"
	"net/http"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/danielgtaylor/huma/v2"
)

type deleteSessionRequest struct {
	ID string `path:"id" doc:"The ID of the session."`
}

func (s *Server) registerSessionDelete(route *apirouting.Router) {
	route.Delete("/agents/sessions/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteSession",
		Summary:       "Delete a session",
		DefaultStatus: http.StatusNoContent,
		Description: "Stops the session if it runs, then deletes its turns, their items and the memories " +
			"that it added. The router does not delete the memories from other sessions or the Stream Chat transcript, " +
			"except for unowned ephemeral sessions (`ephemeral: true` with no owning user), where the router-created " +
			"transcript channel is also hard-deleted. If the memory store fails, the request fails with a 503 " +
			"memory_unavailable, and the session stays stopped. If deleting an ephemeral session's transcript channel " +
			"fails, the request fails with a 503 unavailable and the session row is kept so a retry or the " +
			"24-hour sweep can finish cleanup. Send the delete request again. A client device can call it.",
		Responses:  map[string]*huma.Response{"204": {Description: "The session is deleted"}},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.deleteSession))
}

// deleteSession deletes one of the caller's sessions and what it remembered.
func (s *Server) deleteSession(ctx context.Context, request *deleteSessionRequest) (*struct{}, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if _, failure := s.storedOrLiveSession(ctx, request.ID); failure != nil {
		return nil, failure
	}
	if err := s.sessions.Delete(ctx, request.ID, OwnerFrom(ctx)); err != nil {
		if errors.Is(err, session.ErrChannelDeleteFailed) {
			s.logger.WarnContext(ctx, "could not delete ephemeral transcript channel; keeping session row to retry",
				"session", request.ID)
			return nil, unavailable("the router could not delete the transcript channel of the session now, so it did not delete the session: try again later")
		}
		return nil, memoryFailure(ctx, err, errSessionKept)
	}
	return nil, nil
}
