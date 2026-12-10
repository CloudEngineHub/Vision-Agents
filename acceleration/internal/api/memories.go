package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/memory"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

var (
	errNoMemory = apierr.ErrNoMemory
	// errMemoryUnavailable names no vendor: which store a deployment uses, and what it said,
	// are for the log.
	errMemoryUnavailable = APIError{Type: ErrorTypeUnavailable, Code: codeMemoryUnavailable,
		Message: "the router could not delete the memories now: try again later"}
	errSessionKept = APIError{Type: ErrorTypeUnavailable, Code: codeMemoryUnavailable,
		Message: "the router could not delete the memories of the session now, so it did not delete the session: try again later"}
	errMemoryUnread = APIError{Type: ErrorTypeUnavailable, Code: codeMemoryUnavailable,
		Message: "the router could not read the memories now: try again later"}
	// errOthersMemories refuses a device a user's memories other than its own signed-in user's.
	// A guest is refused its own too: memories are kept by user id alone, so a guest of a
	// signed-in user's id would read that user's.
	errOthersMemories = invalidRequest("a client device can list only the memories of its signed-in user: " +
		"list the memories of other users and of guests from your server")
	errWildcardUser    = invalidRequest(`the user ID must not contain "*"`)
	errBadMemoryCursor = invalidRequest("cursor must be the next_cursor of a page of this list")
)

// memoryPageSize is how many memories a page holds when the caller names no limit.
const memoryPageSize = 50

// maxMemoryPageSize is the largest page a list reads, the limit's maximum.
const maxMemoryPageSize = 200

type truncateMemoriesRequest struct {
	UserID string `path:"user_id" minLength:"1" doc:"The memory user ID, as set in memory.user_id of a session."`
}

type deleteSessionMemoriesRequest struct {
	ID string `path:"id" doc:"The ID of the session."`
}

type listUserMemoriesRequest struct {
	UserID string `path:"user_id" minLength:"1" doc:"The memory user ID, as set in memory.user_id of a session."`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of memories on a page. Defaults to 50. With a cursor, it must be the same as the limit of the previous page."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page."`
}

type listSessionMemoriesRequest struct {
	ID     string `path:"id" doc:"The ID of the session."`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of memories on a page. Defaults to 50. With a cursor, it must be the same as the limit of the previous page."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page."`
}

// UserMemory is one fact an agent remembers about a user.
type UserMemory struct {
	Id        string    `json:"id" doc:"The ID of the memory in the memory store."`
	Text      string    `json:"text" doc:"The text of the fact in the memory store. The memory store usually writes the fact in its own words."`
	UserId    string    `json:"user_id" doc:"The memory user ID that the memory is about."`
	SessionId *string   `json:"session_id,omitempty" doc:"The ID of the session where the memory was learned. It is absent if the memory has no session in the memory store."`
	AgentId   *string   `json:"agent_id,omitempty" doc:"The ID of the agent config of the session where the memory was learned."`
	CreatedAt time.Time `json:"created_at" doc:"The time when the memory was learned."`
	UpdatedAt time.Time `json:"updated_at" doc:"The time of the last change to the memory in the memory store. For example, the memory store changes a memory when a later conversation corrects the fact."`
}

// MemoryPage is a page of memories, in the memory store's order.
type MemoryPage struct {
	Items      []UserMemory `json:"items" nullable:"false"`
	HasMore    bool         `json:"has_more"`
	NextCursor *string      `json:"next_cursor,omitempty"`
}

type memoryPageResponse struct{ Body MemoryPage }

// memoriesDeletedResponse is a delete's 204, with how many memories it removed in a header.
// The count is not a body: SDKs already released accept only an empty 204 from both deletes.
type memoriesDeletedResponse struct {
	Deleted int `header:"X-Deleted-Count" doc:"The number of deleted memories. It is 0 if there were no memories."`
}

// memoryCursor is the page a cursor goes on from, and the size of its pages: the memory store
// pages by number, so a page of another size would start somewhere else.
type memoryCursor struct {
	Page int `json:"p"`
	Size int `json:"s"`
}

func (s *Server) registerMemories(route *apirouting.Router) {
	route.Delete("/agents/users/{user_id}/memories", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "truncateMemories",
		Summary:       "Delete the memories of a user",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes all memories of the user in this app, from all sessions and agents. " +
			"If the app has no memories of the user, the response is a 204. " +
			"If the memory store is not available, the response is a 503. A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The memories are deleted"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusServiceUnavailable},
	}, s.truncateMemories))
	route.Delete("/agents/sessions/{id}/memories", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteSessionMemories",
		Summary:       "Delete the memories of a session",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes all memories from the session, running or ended. Other memories of the user " +
			"do not change. When a session ends, the router does not delete its memories. " +
			"If the memory store is not available, the response is a 503. A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The memories are deleted"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.deleteSessionMemories))
	route.Get("/agents/users/{user_id}/memories", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUserMemories",
		Summary:     "List the memories of a user",
		Description: "Lists the memories of the user in this app, from all sessions and agents. " +
			"After a turn, the memory store can need a few seconds before the list has the new memories.\n\n" +
			"A client device can call it only for its signed-in user. For another user or a guest, " +
			"call it from your server.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of memories"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusServiceUnavailable},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.listUserMemories))
	route.Get("/agents/sessions/{id}/memories", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listSessionMemories",
		Summary:     "List the memories of a session",
		Description: "Lists the memories from the session, running or ended. For a client device, " +
			"the response has only the memories of its own user. A client device can call it for its own sessions.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of memories"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusServiceUnavailable},
		Extensions: map[string]any{clientAccessibleExtension: true},
	}, s.listSessionMemories))
}

// truncateMemories deletes everything the calling app remembers about one user.
func (s *Server) truncateMemories(ctx context.Context, request *truncateMemoriesRequest) (*memoriesDeletedResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoMemory
	}
	if strings.Contains(request.UserID, memory.Wildcard) {
		return nil, errWildcardUser
	}
	deleted, err := s.sessions.TruncateMemories(ctx, customerID, request.UserID)
	if err != nil {
		return nil, memoryFailure(ctx, err, errMemoryUnavailable)
	}
	return &memoriesDeletedResponse{Deleted: deleted}, nil
}

// deleteSessionMemories deletes what one of the caller's sessions learned.
func (s *Server) deleteSessionMemories(ctx context.Context, request *deleteSessionMemoriesRequest) (*memoriesDeletedResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if _, failure := s.storedOrLiveSession(ctx, request.ID); failure != nil {
		return nil, failure
	}
	deleted, err := s.sessions.ForgetSession(ctx, customerID, request.ID)
	if err != nil {
		return nil, memoryFailure(ctx, err, errMemoryUnavailable)
	}
	return &memoriesDeletedResponse{Deleted: deleted}, nil
}

// listUserMemories lists what the calling app remembers about one user: any user's for a
// backend, and only the signed-in user's own for a device.
func (s *Server) listUserMemories(ctx context.Context, request *listUserMemoriesRequest) (*memoryPageResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if kind := KindFrom(ctx); !kind.IsServer() &&
		(kind != auth.KindAuthenticated || request.UserID != CallerFrom(ctx).UserID) {
		return nil, errOthersMemories
	}
	if strings.Contains(request.UserID, memory.Wildcard) {
		return nil, errWildcardUser
	}
	return s.listMemories(ctx, customerID, memory.Of{UserID: request.UserID}, request.Limit, request.Cursor)
}

// listSessionMemories lists what one of the caller's sessions learned. A device is given only
// the memories about its own user: a session a backend opened for the user may have been
// opened with another memory user id.
func (s *Server) listSessionMemories(ctx context.Context, request *listSessionMemoriesRequest) (*memoryPageResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if _, failure := s.storedOrLiveSession(ctx, request.ID); failure != nil {
		return nil, failure
	}
	of := memory.Of{RunID: request.ID}
	if !KindFrom(ctx).IsServer() {
		of.UserID = CallerFrom(ctx).UserID
		// Why: an anonymous caller that named nobody reaches its own session by its id, and a
		// filter with no user in it would list every user's memories of the session.
		if of.UserID == "" {
			return &memoryPageResponse{Body: MemoryPage{Items: []UserMemory{}}}, nil
		}
		// An anonymous caller names itself, so it may name every user.
		if strings.Contains(of.UserID, memory.Wildcard) {
			return nil, errWildcardUser
		}
	}
	return s.listMemories(ctx, customerID, of, request.Limit, request.Cursor)
}

// listMemories reads the page of of's memories the cursor names.
func (s *Server) listMemories(ctx context.Context, customerID string, of memory.Of, limit int, cursor string) (*memoryPageResponse, error) {
	if s.sessions == nil {
		return nil, errNoMemory
	}
	position, err := decodeCursor[memoryCursor](&cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	page := memory.Page{Number: 1, Size: memoryPageSize}
	if limit > 0 {
		page.Size = limit
	}
	if position != nil {
		if limit > 0 && limit != position.Size {
			return nil, invalidRequest("limit must be the same as the limit of the previous page")
		}
		// Why: a cursor is base64 JSON a caller can write, and a page the memory store clamps
		// would be followed by a next cursor that pages from somewhere else.
		if position.Page < 1 || position.Size < 1 || position.Size > maxMemoryPageSize {
			return nil, errBadMemoryCursor
		}
		page = memory.Page{Number: position.Page, Size: position.Size}
	}
	listed, err := s.sessions.ListMemories(ctx, customerID, of, page)
	if err != nil {
		return nil, memoryFailure(ctx, err, errMemoryUnread)
	}
	rendered := MemoryPage{Items: make([]UserMemory, 0, len(listed.Memories)), HasMore: listed.More}
	for _, kept := range listed.Memories {
		rendered.Items = append(rendered.Items, UserMemory{
			Id: kept.ID, Text: kept.Text, UserId: kept.UserID,
			SessionId: optional(kept.RunID), AgentId: optional(kept.AgentID),
			CreatedAt: kept.CreatedAt, UpdatedAt: kept.UpdatedAt,
		})
	}
	if listed.More {
		rendered.NextCursor = encodeCursor(memoryCursor{Page: page.Number + 1, Size: page.Size})
	}
	return &memoryPageResponse{Body: rendered}, nil
}

// memoryFailure is a 400 for a deployment with no memory, unavailable for a memory store
// that failed, and the error itself otherwise.
//
// The store's failure is answered without its words and left for the request log, which
// logs only the error an operation's answer was made from, not one it returned.
func memoryFailure(ctx context.Context, err error, unavailable APIError) error {
	switch {
	case errors.Is(err, session.ErrNoMemory):
		return errNoMemory
	case errors.Is(err, session.ErrMemoryFailed):
		recordFailure(ctx, err, stack.Trace(err))
		return unavailable
	}
	return stack.Wrap(err)
}
