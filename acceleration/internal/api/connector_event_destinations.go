package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/eventforward"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// errNoEventForwarding is every destination operation on a deployment that forwards nothing:
// without connectors there is no key to seal a destination's secret with.
var errNoEventForwarding = notConfigured("connectors", "this deployment cannot forward events")

func eventDestinationNotFound(connectorID, id string) APIError {
	return notFound(fmt.Sprintf("the event destination with ID %q of the connector %q does not exist",
		quote.Value(id), quote.Value(connectorID)))
}

// ConnectorEventDestination is one URL a connector's raw provider events are forwarded to.
// Its signing secret is never shown after it is made.
type ConnectorEventDestination struct {
	ID          string                `json:"id" readOnly:"true"`
	ConnectorID string                `json:"connector_id" readOnly:"true"`
	URL         string                `json:"url"`
	Forward     ConnectorEventForward `json:"forward"`
	// PreviousSecretUntil is store.EventDestination.PreviousUntil while it is ahead.
	PreviousSecretUntil *time.Time `json:"previous_secret_until,omitempty" readOnly:"true" doc:"The end of the period in which the router also signs with the previous secret after a rotation. It is absent if the router signs only with the current secret."`
	CreatedAt           time.Time  `json:"created_at" readOnly:"true"`
	UpdatedAt           time.Time  `json:"updated_at" readOnly:"true" doc:"When the secret was last rotated. Before the first rotation, it is the creation time."`
}

func (*ConnectorEventDestination) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A URL of your app that gets the raw provider events of a connector, for example the Slack " +
		"events block_actions or reaction_added. The router sends each event as a POST, and signs it with the " +
		"secret of the destination in the Standard Webhooks format."
	return schema
}

// ConnectorEventForward is which of a connector's deliveries a destination is sent
// (store.ForwardUnhandled, store.ForwardAll).
type ConnectorEventForward string

func (ConnectorEventForward) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ConnectorEventForward",
		"The deliveries that the destination gets. "+
			"With unhandled, the destination gets the deliveries that the router does not act on, for example a Slack "+
			"button click, a reaction, a modal submission or a message that no agent of the app answers. Use it if "+
			"your own code runs next to the agent of the router. "+
			"With all, the destination gets all verified deliveries, including messages and grant events. It gets "+
			"no URL handshake of the provider. Use it if your app runs its own agent. "+
			"With each value, an agent of the app answers its messages.",
		store.ForwardUnhandled, store.ForwardAll)
}

// ConnectorEventDestinationRequest is a destination to create.
//
// The URL's 2048 is the bound CustomConnectorRequest.Endpoint and ConnectorOAuthClientRequest
// already use here, not a measured one.
type ConnectorEventDestinationRequest struct {
	URL     string                `json:"url" minLength:"1" maxLength:"2048" doc:"The URL of the destination. It must be a public https URL with no userinfo, query or fragment. Its host must not be or resolve to a private, loopback or link-local address."`
	Forward ConnectorEventForward `json:"forward"`
}

func (*ConnectorEventDestinationRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An event destination to create. The router refuses an unknown field."
	schema.AdditionalProperties = false
	return schema
}

// ConnectorEventDestinationSecret is a destination with the signing secret just made for it.
type ConnectorEventDestinationSecret struct {
	Destination ConnectorEventDestination `json:"destination"`
	Secret      string                    `json:"secret" doc:"The Standard Webhooks signing secret: whsec_ and 32 random bytes in base64. Store it: no other response contains it."`
}

func (*ConnectorEventDestinationSecret) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "An event destination and its signing secret."
	return schema
}

// ConnectorEventDestinationPage is a page of a connector's event destinations.
type ConnectorEventDestinationPage struct {
	Items      []ConnectorEventDestination `json:"items"`
	HasMore    bool                        `json:"has_more"`
	NextCursor *string                     `json:"next_cursor,omitempty" doc:"The cursor for the next page. Set it as cursor to get the next page. It is absent on the last page."`
}

type createEventDestinationRequest struct {
	ID   string `path:"id" doc:"The ID of the connector, for example slack_bot. Use stream to select the events of the router."`
	Body ConnectorEventDestinationRequest
}

type listEventDestinationsRequest struct {
	ID string `path:"id" doc:"The ID of the connector, for example slack_bot."`
	// 200 and 25 are store.EventDestinationLimit's.
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of event destinations on a page. Defaults to 25."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. The response is the first page by default."`
}

type eventDestinationRequest struct {
	ID            string `path:"id" doc:"The ID of the connector, for example slack_bot."`
	DestinationID string `path:"destination_id" doc:"The ID of the event destination."`
}

type eventDestinationSecretResponse struct {
	Body ConnectorEventDestinationSecret
}

type listEventDestinationsResponse struct {
	Body ConnectorEventDestinationPage
}

// registerEventDestinations declares the operations on a connector's event destinations. All
// four are server-side only: a destination's secret is the app's backend's to hold, as every
// connector operation is (registerConnectors).
func (s *Server) registerEventDestinations(route *apirouting.Router) {
	route.Post("/agents/connectors/{id}/event-destinations", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "createConnectorEventDestination",
		Summary:       "Create an event destination",
		DefaultStatus: http.StatusCreated,
		Description: "Creates an event destination: a URL that gets the raw provider events of the connector. " +
			"The router forwards only the events of a provider app of your app, for example your Slack app. " +
			"A connector can have " + fmt.Sprint(store.MaxEventDestinations) + " event destinations or fewer. " +
			"The response contains the signing secret of the destination. No other response contains it.\n\n" +
			"The router sends each event as a POST. " +
			"It has the body, the Content-Type, and the signature and timestamp headers of the provider. " +
			"It adds the Standard Webhooks headers webhook-id, webhook-timestamp and webhook-signature. " +
			"After a 2xx response, the router does not send the event again. " +
			"After a 5xx, a 429 or no response, the router sends the event again. " +
			"It sends it after 5 s, 5 min, 30 min and 2 h. " +
			"After other responses, the router does not send the event again. " +
			"The signature headers of the provider are present only while the check of the provider accepts them. " +
			"For Slack, this is until X-Slack-Request-Timestamp is 5 minutes old. " +
			"A later send has only the Content-Type header of the provider, for example a retry after 5 min. " +
			"Verify such a send with webhook-signature. " +
			"The webhook-id is the same for all sends of one provider event. " +
			"The router makes it from the event ID of the provider. For Slack, it is event_id, or " +
			"trigger_id for an interaction. If the event has no ID, the router makes it from the body.\n\n" +
			"A Slack reply that does not mention the bot can arrive before the agent joins the thread. " +
			"Such a reply is unhandled when it arrives. " +
			"The mention that starts the thread can arrive in the next 10 minutes, for example as a Slack retry. " +
			"Then the agent also answers the reply. The router does not cancel the event that it sent for the reply. " +
			"The router sends no event to report that the agent answered the reply.\n\n" +
			"With the connector ID `stream`, the destination gets the events of the router. These events need no " +
			"provider app. The router sends `account.balance_low` when the balance of the organization is at or " +
			"below its warning threshold. It sends `account.balance_exhausted` when the balance is 0 or lower. " +
			"The router sends each event once for each crossing, to all `stream` destinations of all apps of the " +
			"organization. The `forward` field of the destination has no effect on these events. " +
			"The balance includes only finished work. For this reason, it can be higher than X-Stream-Balance-Micros. " +
			"After a change to the credit of the organization, the router can send the events again. " +
			"Such a change is a top-up, a grant, a refund or an adjustment. The body is " +
			"`{type, timestamp, data: {organization_id, app_id, balance_micros, threshold_micros, tier}}`. " +
			"The webhook-id is `balance:<organization>:<kind>:<granted_micros>`.\n\n" +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"201": {Description: "The event destination and its secret"}},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict},
	}, s.createEventDestination))
	route.Get("/agents/connectors/{id}/event-destinations", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listConnectorEventDestinations",
		Summary:     "List the event destinations of a connector",
		Description: "Lists the event destinations of the connector, newest first, without their secrets. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of event destinations"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listEventDestinations))
	route.Delete("/agents/connectors/{id}/event-destinations/{destination_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteConnectorEventDestination",
		Summary:       "Delete an event destination",
		DefaultStatus: http.StatusNoContent,
		Description: "Deletes the event destination and all forwards to it that the router did not send yet. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"204": {Description: "The event destination is deleted"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.deleteEventDestination))
	route.Post("/agents/connectors/{id}/event-destinations/{destination_id}/rotate-secret", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "rotateConnectorEventDestinationSecret",
		Summary:     "Rotate the signing secret of an event destination",
		Description: "Makes a new signing secret for the event destination and returns it. No other response contains it. " +
			"For the next 24 hours, the router signs each forward with the new and the old secret. The " +
			"webhook-signature header contains the two signatures, with a space between them. If you rotate again " +
			"in these 24 hours, the router deletes the oldest secret. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The event destination and its new secret"}},
		Errors:    []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.rotateEventDestinationSecret))
}

// createEventDestination adds a destination for a connector that takes provider events.
func (s *Server) createEventDestination(ctx context.Context, request *createEventDestinationRequest) (*eventDestinationSecretResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.eventForwarder == nil {
		return nil, errNoEventForwarding
	}
	// The router's own events need no provider app.
	connectorID := store.StreamSource
	if request.ID != store.StreamSource {
		definition, err := s.store.ConnectorDefinitions.Latest(ctx, customerID, request.ID)
		if errors.Is(err, store.ErrNoConnectorDefinition) {
			return nil, apierr.ConnectorNotFound(quote.Value(request.ID))
		}
		if err != nil {
			return nil, err
		}
		if definition.Manifest.Channel == nil {
			return nil, invalidRequest(fmt.Sprintf("the connector with ID %q does not get provider events", quote.Value(definition.ID)))
		}
		connectorID = definition.ID
	}
	sent := request.Body
	// One answer for every refusal, as customManifest gives: egress's own errors tell a name
	// that does not resolve from one that resolves to a private address.
	if err := s.eventForwarder.CheckURL(ctx, sent.URL); err != nil {
		return nil, invalidRequest("url must be a public https URL without userinfo, query or fragment")
	}
	destination := store.EventDestination{
		ID: uuid.NewString(), CustomerID: customerID, ConnectorID: connectorID, URL: sent.URL, Forward: string(sent.Forward),
	}
	secret, err := s.eventForwarder.NewSecret(ctx, customerID, destination.ConnectorID, destination.ID)
	if err != nil {
		return nil, err
	}
	destination.SecretSealed, destination.KEKVersion, destination.SecretDataKeyVersion = secret.Sealed, secret.Version,
		secret.DataKeyVersion
	err = s.store.EventDestinations.Insert(ctx, &destination)
	// 409: the request conflicts with the state of the resource (RFC 9110 section 15.5.10).
	if errors.Is(err, store.ErrEventDestinationsFull) {
		return nil, conflict(fmt.Sprintf("the connector with ID %q already has the maximum of %d event destinations: delete one first",
			quote.Value(destination.ConnectorID), store.MaxEventDestinations))
	}
	if err != nil {
		return nil, err
	}
	return &eventDestinationSecretResponse{Body: ConnectorEventDestinationSecret{
		Destination: toEventDestination(destination), Secret: secret.Plain,
	}}, nil
}

// listEventDestinations lists a connector's destinations, a page at a time.
func (s *Server) listEventDestinations(ctx context.Context, request *listEventDestinationsRequest) (*listEventDestinationsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.eventForwarder == nil {
		return nil, errNoEventForwarding
	}
	cursor, err := decodeCursor[store.EventDestinationPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.EventDestinations.Select(ctx, customerID, store.EventDestinationFilter{ConnectorID: request.ID, Limit: request.Limit, After: cursor})
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.EventDestinationLimit(request.Limit))
	listed := ConnectorEventDestinationPage{Items: make([]ConnectorEventDestination, 0, len(kept)), HasMore: more}
	for _, destination := range kept {
		listed.Items = append(listed.Items, toEventDestination(destination))
	}
	if more {
		last := kept[len(kept)-1]
		listed.NextCursor = encodeCursor(store.EventDestinationPosition{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	return &listEventDestinationsResponse{Body: listed}, nil
}

// deleteEventDestination removes one of a connector's destinations.
func (s *Server) deleteEventDestination(ctx context.Context, request *eventDestinationRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.eventForwarder == nil {
		return nil, errNoEventForwarding
	}
	err := s.store.EventDestinations.Delete(ctx, customerID, request.ID, request.DestinationID)
	if errors.Is(err, store.ErrNoEventDestination) {
		return nil, eventDestinationNotFound(request.ID, request.DestinationID)
	}
	return nil, err
}

// rotateEventDestinationSecret gives a destination a new secret, the old one signing beside it
// for eventforward.RotationOverlap.
func (s *Server) rotateEventDestinationSecret(ctx context.Context, request *eventDestinationRequest) (*eventDestinationSecretResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil || s.eventForwarder == nil {
		return nil, errNoEventForwarding
	}
	secret, err := s.eventForwarder.NewSecret(ctx, customerID, request.ID, request.DestinationID)
	if err != nil {
		return nil, err
	}
	destination, err := s.store.EventDestinations.RotateSecret(ctx, customerID, request.ID, request.DestinationID,
		secret.Sealed, secret.Version, secret.DataKeyVersion, eventforward.RotationOverlap(time.Now()))

	if errors.Is(err, store.ErrNoEventDestination) {
		return nil, eventDestinationNotFound(request.ID, request.DestinationID)
	}
	if err != nil {
		return nil, err
	}
	return &eventDestinationSecretResponse{Body: ConnectorEventDestinationSecret{
		Destination: toEventDestination(destination), Secret: secret.Plain,
	}}, nil
}

func toEventDestination(destination store.EventDestination) ConnectorEventDestination {
	shown := ConnectorEventDestination{
		ID:          destination.ID,
		ConnectorID: destination.ConnectorID,
		URL:         destination.URL,
		Forward:     ConnectorEventForward(destination.Forward),
		CreatedAt:   destination.CreatedAt,
		UpdatedAt:   destination.UpdatedAt,
	}
	if destination.PreviousUntil != nil && destination.PreviousUntil.After(time.Now()) {
		shown.PreviousSecretUntil = destination.PreviousUntil
	}
	return shown
}
