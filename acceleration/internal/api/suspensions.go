package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var errNoSuspensions = notConfigured("suspensions", "this deployment cannot store telephony suspensions")

// telephonySuspensionNotFound is the error for an app whose telephony is not suspended.
func telephonySuspensionNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the telephony suspension of the app with ID %q does not exist", quote.Value(id)))
}

// TelephonySuspension is an app Stream staff stopped from using the phone.
type TelephonySuspension struct {
	CustomerId  string    `json:"customer_id" doc:"The ID of the suspended app."`
	Reason      string    `json:"reason" doc:"The reason for the suspension, for Stream staff. The app never sees it."`
	SuspendedBy string    `json:"suspended_by" doc:"The person who suspended the app."`
	SuspendedAt time.Time `json:"suspended_at" doc:"The time of the suspension or of its last change."`
}

// SuspendTelephonyRequest suspends an app's telephony.
type SuspendTelephonyRequest struct {
	Reason      string `json:"reason" minLength:"1" maxLength:"4096" doc:"The reason for the suspension. The app never sees it. It must not be blank."`
	SuspendedBy string `json:"suspended_by" minLength:"1" maxLength:"255" doc:"The person who suspends the app. It must not be blank."`
}

type telephonySuspensionRequest struct {
	AppID string `path:"app_id" doc:"The ID of the app."`
}

type suspendTelephonyRequest struct {
	AppID string `path:"app_id" doc:"The ID of the app."`
	Body  SuspendTelephonyRequest
}

type telephonySuspensionResponse struct {
	Body TelephonySuspension
}

// getTelephonySuspension says why an app's telephony is suspended.
func (s *Server) getTelephonySuspension(ctx context.Context, request *telephonySuspensionRequest) (*telephonySuspensionResponse, error) {
	if s.store == nil {
		return nil, errNoSuspensions
	}
	suspension, err := s.store.TelephonySuspensions.Get(ctx, request.AppID)
	if errors.Is(err, store.ErrNotSuspended) {
		return nil, telephonySuspensionNotFound(request.AppID)
	}
	if err != nil {
		return nil, err
	}
	return &telephonySuspensionResponse{Body: telephonySuspension(suspension)}, nil
}

// suspendTelephony stops an app using the phone.
func (s *Server) suspendTelephony(ctx context.Context, request *suspendTelephonyRequest) (*telephonySuspensionResponse, error) {
	if s.store == nil {
		return nil, errNoSuspensions
	}
	suspension := store.TelephonySuspension{
		CustomerID:  request.AppID,
		Reason:      strings.TrimSpace(request.Body.Reason),
		SuspendedBy: strings.TrimSpace(request.Body.SuspendedBy),
	}
	if suspension.Reason == "" || suspension.SuspendedBy == "" {
		return nil, invalidRequest("reason and suspended_by must not be blank")
	}
	if err := s.store.TelephonySuspensions.Upsert(ctx, &suspension); err != nil {
		return nil, err
	}
	s.logger.Info("suspended an app's telephony",
		"app_id", suspension.CustomerID, "suspended_by", suspension.SuspendedBy)
	return &telephonySuspensionResponse{Body: telephonySuspension(suspension)}, nil
}

// liftTelephonySuspension lets an app use the phone again.
func (s *Server) liftTelephonySuspension(ctx context.Context, request *telephonySuspensionRequest) (*struct{}, error) {
	if s.store == nil {
		return nil, errNoSuspensions
	}
	err := s.store.TelephonySuspensions.Delete(ctx, request.AppID)
	if errors.Is(err, store.ErrNotSuspended) {
		return nil, telephonySuspensionNotFound(request.AppID)
	}
	if err != nil {
		return nil, err
	}
	s.logger.Info("lifted an app's telephony suspension", "app_id", request.AppID)
	return nil, nil
}

func telephonySuspension(suspension store.TelephonySuspension) TelephonySuspension {
	return TelephonySuspension{
		CustomerId:  suspension.CustomerID,
		Reason:      suspension.Reason,
		SuspendedBy: suspension.SuspendedBy,
		SuspendedAt: suspension.SuspendedAt,
	}
}

// registerSuspensions declares Stream staff's suspension of an app's telephony.
func (s *Server) registerSuspensions(route *apirouting.Router) {
	staffErrors := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	path := "/apps/{app_id}/telephony-suspension"
	route.Get(path, apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getTelephonySuspension",
		Summary:     "Get the telephony suspension of an app",
		Description: "Gets the telephony suspension of an app. If the app is not suspended, the response is a 404. " +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The suspension"}},
		Errors:    staffErrors,
	}, s.getTelephonySuspension))
	route.Put(path, apirouting.LegacyHumaController(huma.Operation{
		OperationID: "suspendTelephony",
		Summary:     "Suspend the telephony of an app",
		Description: "Stops the telephony of an app, for abuse or fraud. While the app is suspended, it cannot buy " +
			"numbers, place calls or transfers, answer incoming calls or start campaigns. Its running campaigns " +
			"pause at their next call. Calls in progress continue. For an app that is already suspended, the " +
			"request replaces the reason. Only Stream staff can call it, with a management JWT that has the scope `manage`.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The suspension"}},
		Errors:    staffErrors,
	}, s.suspendTelephony))
	route.Delete(path, apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "liftTelephonySuspension",
		Summary:       "Lift the telephony suspension of an app",
		DefaultStatus: http.StatusNoContent,
		Description: "Lets the app use telephony again. Its paused campaigns stay paused until the app starts " +
			"them. If the app is not suspended, the response is a 404. Only Stream staff can call it, with a management " +
			"JWT that has the scope `manage`.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"204": {Description: "The suspension is lifted"}},
		Errors:    staffErrors,
	}, s.liftTelephonySuspension))
}
