package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var (
	errNoUserLinks = notConfigured("user_phones", "this deployment cannot link users to phone numbers")
	// errPhoneTaken names neither the number nor the other user: the caller sent the one and
	// may not learn the other.
	errPhoneTaken = APIError{Type: ErrorTypeConflict, Code: codePhoneTaken,
		Message: "the phone number is linked to another user of this app: unlink it from that user first"}
)

// AgentUserRequest is what the customer's backend knows about one of its users.
type AgentUserRequest struct {
	Phone               *string    `json:"phone" nullable:"true" example:"+15551234567" doc:"The phone number of the user in E.164, with the plus. After the link, the SMS, WhatsApp messages and iMessages from this number share one omni-channel with the app chat of the user, for each agent of the app. Set null to unlink the number of the user. A new number replaces the old number."`
	IncludePhoneHistory *bool      `json:"include_phone_history,omitempty" doc:"The part of the past of the number before this request that the user reads. With true, the user reads all of it. With false, the user reads none of it, from this request on. By default, the user reads the past of a new number from the link on. For the current number of the user, the stored value applies."`
	PhoneHistorySince   *time.Time `json:"phone_history_since,omitempty" doc:"The time from which the user reads the past of the number, in RFC 3339, for example 2026-11-02T00:00:00Z. The user reads no conversation that started before it. It must not be in the future."`
}

func (*AgentUserRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An end user of the app, identified by the app backend. phone is required: " +
		"a number, or null for no number."
	return schema
}

// AgentUser is what the router holds about one of the app's users.
type AgentUser struct {
	UserID              string     `json:"user_id" doc:"The Stream user ID, from the token of the app."`
	Phone               *string    `json:"phone" nullable:"true" example:"+15551234567" doc:"The number of the user, in E.164. It is null if the user has no number."`
	IncludePhoneHistory *bool      `json:"include_phone_history,omitempty" doc:"If true, the user reads all of the past of the number. It is absent if phone_history_since is set or the user has no number."`
	PhoneHistorySince   *time.Time `json:"phone_history_since,omitempty" doc:"The time from which the user reads the past of the number: the time of the link, the time of a request with include_phone_history false, or the phone_history_since that you set. It is absent if include_phone_history is true or the user has no number."`
}

type getUserRequest struct {
	UserID string `path:"user_id" minLength:"1" doc:"The Stream user ID of the user in the app chat, from the token of the app."`
}

type putUserRequest struct {
	UserID string `path:"user_id" minLength:"1" doc:"The Stream user ID of the user in the app chat, from the token of the app."`
	Body   AgentUserRequest
}

type putUserResponse struct {
	Body AgentUser
}

func (s *Server) registerUserPhones(route *apirouting.Router) {
	route.Put("/agents/users/{user_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateUser",
		Summary:     "Link a user to a phone number",
		Description: "Links a user of the app and a phone number as one person. " +
			"After the link, the app chat of the person and the texts and calls from the number share one omni-channel. " +
			"There is one omni-channel for each agent of the app. " +
			"The app chat and the SMS, WhatsApp and iMessage threads of the number share their episode cards. " +
			"A call from the number has access only to the episode cards of the number. " +
			"The app chat has no access to the cards of the calls.\n\n" +
			"The past of the number before the link is not part of the omni-channel. " +
			"If the agent has episode_cards set to record or on at the time of the link, these rules apply. " +
			"The earlier conversations of the number do not move to the shared omni-channel. A conversation in progress does not move either. " +
			"The app chat of the user has no access to the cards of these conversations. " +
			"If episode_cards is not record or on at the time of the link, and the app chat and the number each had an omni-channel before the link, both use the older one. " +
			"The user has no access to the earlier cards of the number, including after the agent turns on episode_cards. " +
			"If the agent has episode_cards set to record or on, a session on a thread of the number " +
			"gets no message from before the link. The thread is an SMS, WhatsApp or iMessage thread.\n\n" +
			"If you set include_phone_history to true, the user has access to all of the past of the number. " +
			"If you set phone_history_since, the user has access to the past of the number from that time. " +
			"The user has access to this past in the cards of the number and in the sessions on its threads. The router moves no message. " +
			"You cannot set both include_phone_history to true and phone_history_since. If you do, the response is a 400. " +
			"If include_phone_history is false and you set phone_history_since, phone_history_since applies.\n\n" +
			"In an app, a user has one number. A number has one user. " +
			"If another user of the app has the number, the response is a 409 phone_taken. " +
			"The same user ID in another Stream app is another person. " +
			"If you set the same number again and you set neither include_phone_history nor phone_history_since, nothing changes. " +
			"A new number replaces the old number. The old number then has no access to the cards of the user. " +
			"With null, the router unlinks the number. That number then has no access to the cards of the user.\n\n" +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The user, as the router stores it now"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusConflict},
	}, s.putUser))
	route.Get("/agents/users/{user_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getUser",
		Summary:     "Get the phone link of a user",
		Description: "Gets the number of a user of the app, and the part of the past of the number before the link " +
			"that the user reads. For a user with no number, phone is null. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The user, as the router stores it"}},
		Errors:    []int{http.StatusUnauthorized, http.StatusForbidden},
	}, s.getUser))
}

// getUser is one of the caller's users as their link is stored.
func (s *Server) getUser(ctx context.Context, request *getUserRequest) (*putUserResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoUserLinks
	}
	app, err := s.userApp(ctx, customerID)
	if err != nil {
		return nil, err
	}
	return s.storedUser(ctx, customerID, app, request.UserID)
}

// storedUser is a user as their link is stored: the number, and the boundary of its past as
// one of the two fields.
func (s *Server) storedUser(ctx context.Context, customerID string, app int64, userID string) (*putUserResponse, error) {
	answer := &putUserResponse{Body: AgentUser{UserID: userID}}
	phone, since, linked, err := s.store.UserPhones.Linked(ctx, customerID, app, userID)
	if err != nil || !linked {
		return answer, err
	}
	answer.Body.Phone = &phone
	if since == nil {
		all := true
		answer.Body.IncludePhoneHistory = &all
	} else {
		at := since.UTC()
		answer.Body.PhoneHistorySince = &at
	}
	return answer, nil
}

// userApp is the app a request about a user acts in: its pin, 0 for the deployment's own.
func (s *Server) userApp(ctx context.Context, customerID string) (int64, error) {
	if s.stream == nil {
		return 0, nil
	}
	return s.stream.Pin(ctx, customerID)
}

// parsePhoneHistory is how much of the number's past a PUT gives the user, nil for no word on it.
func parsePhoneHistory(request AgentUserRequest) (*store.PhoneHistory, error) {
	include, since := request.IncludePhoneHistory, request.PhoneHistorySince
	if request.Phone == nil && (include != nil || since != nil) {
		return nil, invalidRequest("if you set include_phone_history or phone_history_since, phone must not be null")
	}
	if include != nil && *include && since != nil {
		return nil, invalidRequest("you cannot set both include_phone_history true and phone_history_since")
	}
	if since != nil && since.After(time.Now()) {
		return nil, invalidRequest("phone_history_since must not be in the future")
	}
	switch {
	case since != nil:
		return &store.PhoneHistory{Since: *since}, nil
	case include != nil:
		return &store.PhoneHistory{All: *include}, nil
	}
	return nil, nil
}

// putUser links one of the caller's users to a number, or unlinks them.
func (s *Server) putUser(ctx context.Context, request *putUserRequest) (*putUserResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoUserLinks
	}
	history, err := parsePhoneHistory(request.Body)
	if err != nil {
		return nil, err
	}
	app, err := s.userApp(ctx, customerID)
	if err != nil {
		return nil, err
	}
	if request.Body.Phone == nil {
		return &putUserResponse{Body: AgentUser{UserID: request.UserID}}, s.store.UserPhones.Unlink(ctx, customerID, app, request.UserID)
	}
	// Unlinking stays open above, so a number kept under such an id before can still be let go.
	if failure, refused := refuseReservedUserID("user_id", request.UserID); refused {
		return nil, failure
	}
	person, err := omnichannel.Phone(*request.Body.Phone)
	if err != nil {
		return nil, invalidRequest("phone must be a number in E.164, for example +15551234567")
	}
	err = s.store.UserPhones.Link(ctx, &store.UserPhone{CustomerID: customerID, StreamAppPK: app,
		UserID: request.UserID, Phone: person.Address, History: history})
	if errors.Is(err, store.ErrPhoneTaken) {
		return nil, errPhoneTaken
	}
	if err != nil {
		return nil, err
	}
	return s.storedUser(ctx, customerID, app, request.UserID)
}
