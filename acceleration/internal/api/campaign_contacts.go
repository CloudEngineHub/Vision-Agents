package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/nyaruka/phonenumbers"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/campaign"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

var (
	errDuplicateContact = APIError{
		Type: ErrorTypeConflict, Code: codeContactDuplicate,
		Message: "another contact of the campaign has the same to_number",
	}.WithExceptionFields(map[string]string{"to_number": "another contact of the campaign has this number"})
	// errContactsFixed is a change to one contact once the campaign has launched, when calls may
	// already have been made to them.
	errContactsFixed = APIError{
		Type: ErrorTypeConflict, Code: codeCampaignLocked,
		Message: "the campaign is not a draft: stop the contact instead",
	}
)

// contactNotFound is the error for a contact that the campaign does not have.
func contactNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the contact with ID %q does not exist", quote.Value(id)))
}

const (
	defaultContactPage = 50
	maxVariableLength  = 1000
	maxVariables       = 50
)

// contactPosition is the last contact of a page.
type contactPosition struct {
	Seq int64 `json:"s"`
}

// listCampaignContacts returns a page of a campaign's contacts, in the order they are rung.
func (s *Server) listCampaignContacts(ctx context.Context, request *listCampaignContactsRequest) (*listCampaignContactsResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	after, err := decodeCursor[contactPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	filter := store.ContactFilter{Stage: string(request.Stage), Number: request.Number}
	if after != nil {
		filter.After = &after.Seq
	}
	limit := cmp.Or(request.Limit, defaultContactPage)
	filter.Limit = limit + 1
	found, err := s.store.CampaignContacts.Select(ctx, current.ID, filter)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, limit)
	items, err := s.loadCampaignContacts(ctx, current, kept)
	if err != nil {
		return nil, err
	}
	rendered := ContactPage{Items: items, HasMore: more}
	if more {
		rendered.NextCursor = encodeCursor(contactPosition{Seq: kept[len(kept)-1].Seq})
	}
	return &listCampaignContactsResponse{Body: rendered}, nil
}

// addCampaignContacts adds people to ring to a draft, or to an auto-enroll campaign that has not
// ended. A row that cannot be rung is refused and the rest are added.
func (s *Server) addCampaignContacts(ctx context.Context, request *addCampaignContactsRequest) (*addCampaignContactsResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	country := strings.ToUpper(cmp.Or(value(request.Body.DefaultCountry), current.DefaultCountry, "US"))
	if phonenumbers.GetCountryCodeForRegion(country) == 0 {
		return nil, invalidRequest(fmt.Sprintf(`the country code %q is not a known ISO 3166-1 alpha-2 code: use a code such as "US"`, quote.Value(country)))
	}

	sent := request.Body.Contacts
	refused := []RefusedContact{}
	contacts := make([]store.Contact, 0, len(sent))
	// sentAt is each contact's index in the request, which a duplicate is reported by.
	sentAt := make([]int, 0, len(sent))
	for index, input := range sent {
		contact, reason := contactFrom(input, country)
		if reason != "" {
			refused = append(refused, RefusedContact{Index: index, ToNumber: input.ToNumber, Reason: reason})
			continue
		}
		contacts = append(contacts, contact)
		sentAt = append(sentAt, index)
	}

	// The store checks again under its lock; this covers a request with no row to store.
	if !current.TakesContacts() {
		return nil, errCampaignLocked
	}
	answer := AddContactsResponse{Refused: refused}
	if len(contacts) > 0 {
		added, duplicates, err := s.store.CampaignContacts.InsertMany(ctx, current.ID, contacts)
		if errors.Is(err, store.ErrCampaignLocked) {
			return nil, errCampaignLocked
		}
		if errors.Is(err, store.ErrTooManyContacts) {
			return nil, invalidRequest(fmt.Sprintf("the campaign with ID %q must have %d contacts or fewer",
				quote.Value(current.ID), store.MaxCampaignContacts))
		}
		if err != nil {
			return nil, err
		}
		answer.Added = len(added)
		for _, duplicate := range duplicates {
			index := sentAt[duplicate]
			answer.Refused = append(answer.Refused, RefusedContact{Index: index, ToNumber: sent[index].ToNumber, Reason: RefusedReasonDuplicate})
		}
		slices.SortFunc(answer.Refused, func(a, b RefusedContact) int { return a.Index - b.Index })
	}
	return &addCampaignContactsResponse{Body: answer}, nil
}

// contactFrom reads one row of a request, or says why it cannot be rung.
func contactFrom(input ContactInput, country string) (store.Contact, RefusedReason) {
	number, err := phonenumbers.Parse(input.ToNumber, country)
	if err != nil || !phonenumbers.IsPossibleNumber(number) {
		return store.Contact{}, RefusedReasonInvalidNumber
	}
	if len(input.Variables) > maxVariables {
		return store.Contact{}, RefusedReasonInvalidVariable
	}
	for name, text := range input.Variables {
		// A value is put into the agent's prompt, where a line of its own reads as an instruction.
		if !campaign.VariableName.MatchString(name) || utf8.RuneCountInString(text) > maxVariableLength || strings.ContainsAny(text, "\r\n") {
			return store.Contact{}, RefusedReasonInvalidVariable
		}
	}
	zone := value(input.TimeZone)
	if zone != "" {
		// Local is the router's own zone, which says nothing about where the person is.
		if _, err := time.LoadLocation(zone); err != nil || zone == "Local" {
			return store.Contact{}, RefusedReasonInvalidTimeZone
		}
	}
	return store.Contact{
		ToNumber:     phonenumbers.Format(number, phonenumbers.E164),
		Variables:    input.Variables,
		TimeZone:     zone,
		Instructions: value(input.Instructions),
	}, ""
}

// updateCampaignContact changes one contact of a draft. A field left out keeps its value.
func (s *Server) updateCampaignContact(ctx context.Context, request *updateCampaignContactRequest) (*campaignContactResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	if current.State != store.Draft {
		return nil, errContactsFixed
	}
	body := request.Body
	country := strings.ToUpper(cmp.Or(current.DefaultCountry, "US"))
	changed, err := s.store.CampaignContacts.Update(ctx, current.ID, request.ContactId, func(found store.Contact) (store.Contact, error) {
		input := ContactInput{
			ToNumber:     found.ToNumber,
			Variables:    found.Variables,
			TimeZone:     &found.TimeZone,
			Instructions: &found.Instructions,
		}
		if body.ToNumber != nil {
			input.ToNumber = *body.ToNumber
		}
		if body.Variables != nil {
			input.Variables = body.Variables
		}
		if body.TimeZone != nil {
			input.TimeZone = body.TimeZone
		}
		if body.Instructions != nil {
			input.Instructions = body.Instructions
		}
		contact, reason := contactFrom(input, country)
		if reason != "" {
			message := fmt.Sprintf("the change to the contact with ID %q has the error %q",
				quote.Value(request.ContactId), string(reason))
			return store.Contact{}, invalidRequest(message).WithExceptionFields(map[string]string{refusedFields[reason]: message})
		}
		return contact, nil
	})
	var refused APIError
	switch {
	case errors.As(err, &refused):
		return nil, refused
	case errors.Is(err, store.ErrDuplicateContact):
		return nil, errDuplicateContact
	case errors.Is(err, store.ErrCampaignLocked):
		return nil, errContactsFixed
	case errors.Is(err, store.ErrNoCampaignContact):
		return nil, contactNotFound(request.ContactId)
	case err != nil:
		return nil, err
	}
	return s.contactAnswer(ctx, current, changed.ID)
}

// deleteCampaignContact removes one contact of a draft.
func (s *Server) deleteCampaignContact(ctx context.Context, request *campaignContactRequest) (*struct{}, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	if current.State != store.Draft {
		return nil, errContactsFixed
	}
	err = s.store.CampaignContacts.Delete(ctx, current.ID, request.ContactId)
	switch {
	case errors.Is(err, store.ErrNoCampaignContact):
		return nil, contactNotFound(request.ContactId)
	case errors.Is(err, store.ErrCampaignLocked):
		return nil, errContactsFixed
	case err != nil:
		return nil, err
	}
	return nil, nil
}

// deleteCampaignContacts removes every contact of a draft.
func (s *Server) deleteCampaignContacts(ctx context.Context, request *campaignRequest) (*struct{}, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	err = s.store.CampaignContacts.DeleteAll(ctx, current.ID)
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, errCampaignLocked
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// getCampaignContact returns one contact with its attempts.
func (s *Server) getCampaignContact(ctx context.Context, request *campaignContactRequest) (*campaignContactResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	return s.contactAnswer(ctx, current, request.ContactId)
}

// stopCampaignContact leaves one contact unrung.
func (s *Server) stopCampaignContact(ctx context.Context, request *campaignContactRequest) (*campaignContactResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	err = s.store.CampaignContacts.Stop(ctx, current.ID, request.ContactId)
	if errors.Is(err, store.ErrNoCampaignContact) {
		return nil, contactNotFound(request.ContactId)
	}
	if err != nil {
		return nil, err
	}
	return s.contactAnswer(ctx, current, request.ContactId)
}

// contactAnswer renders one contact of a campaign with every dial made to them.
func (s *Server) contactAnswer(ctx context.Context, current store.Campaign, contactID string) (*campaignContactResponse, error) {
	contact, attempts, err := s.store.CampaignContacts.Get(ctx, current.ID, contactID)
	if errors.Is(err, store.ErrNoCampaignContact) {
		return nil, contactNotFound(contactID)
	}
	if err != nil {
		return nil, err
	}
	rendered, err := s.loadCampaignContacts(ctx, current, []store.Contact{contact})
	if err != nil {
		return nil, err
	}
	answer := rendered[0]
	answer.Attempts = make([]ContactAttempt, 0, len(attempts))
	for _, attempt := range attempts {
		shown := ContactAttempt{
			Attempt:   attempt.Attempt,
			Dial:      attempt.Dial,
			CallId:    optional(attempt.CallID),
			Result:    attempt.Result,
			Outcome:   optional(attempt.Outcome),
			StartedAt: attempt.StartedAt,
			EndedAt:   attempt.EndedAt,
		}
		if attempt.CallOutcome != "" {
			called := CallOutcome(attempt.CallOutcome)
			shown.CallOutcome = &called
		}
		answer.Attempts = append(answer.Attempts, shown)
	}
	return &campaignContactResponse{Body: answer}, nil
}

// loadCampaignContacts renders a campaign's contacts for the wire, counting the attempts of all of them
// at once.
func (s *Server) loadCampaignContacts(ctx context.Context, current store.Campaign, contacts []store.Contact) ([]Contact, error) {
	hours, err := campaign.ParseCallingHours(current.CallingHours)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: campaign %s calling hours: %w", current.ID, err))
	}
	sequence, err := campaign.ParseSequence(current.Sequence)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: campaign %s sequence: %w", current.ID, err))
	}
	ids := make([]string, 0, len(contacts))
	for _, contact := range contacts {
		ids = append(ids, contact.ID)
	}
	made, err := s.store.CampaignAttempts.Made(ctx, ids)
	if err != nil {
		return nil, err
	}

	total := len(sequence.First().Attempts)
	rendered := make([]Contact, 0, len(contacts))
	for _, contact := range contacts {
		stage := ContactStage(contact.Stage)
		if contact.Stage == store.AwaitingOutcome {
			stage = ContactStageInProgress
		}
		// A claim leaves the time the contact was due, which is past once a call is under way.
		var nextAttempt *time.Time
		if contact.Stage == store.Enrolled {
			nextAttempt = contact.NextAttemptAt
		}
		variables := contact.Variables
		if variables == nil {
			variables = map[string]string{}
		}
		rendered = append(rendered, Contact{
			Id:            contact.ID,
			ToNumber:      contact.ToNumber,
			Variables:     variables,
			TimeZone:      optional(contact.TimeZone),
			Zone:          hours.Zone(contact.TimeZone, contact.ToNumber).String(),
			Stage:         stage,
			AttemptsMade:  made[contact.ID],
			AttemptsTotal: total,
			NextAttemptAt: nextAttempt,
			Outcome:       optional(contact.Outcome),
			Converted:     contact.Converted,
			Reason:        optional(contact.Reason),
			CallId:        optional(contact.CallID),
			CreatedAt:     contact.CreatedAt,
		})
	}
	return rendered, nil
}

// registerCampaignContacts declares the operations served in campaign_contacts.go.
func (s *Server) registerCampaignContacts(route *apirouting.Router) {
	failures := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	route.Get("/agents/campaigns/{id}/contacts", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listCampaignContacts",
		Summary:     "List the contacts of a campaign",
		Description: "Lists the contacts of the campaign. The first added contact is first. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "A page of contacts"},
		},
		Errors: failures,
	}, s.listCampaignContacts))
	route.Post("/agents/campaigns/{id}/contacts", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "addCampaignContacts",
		Summary:     "Add contacts to a campaign",
		Description: "Adds contacts to a draft campaign, or to an auto_enroll campaign that is scheduled, running or paused. " +
			"For other campaigns, the response is a 409 with the code campaign_locked. " +
			"If the campaign is not a draft, a new contact starts on the first step at the next calling hours, " +
			"or at start_at if start_at is in the future. Contacts that opted out of calls then get the stage rejected and get no call. " +
			"The router stores each number in E.164 format. A number without a country code uses default_country. " +
			"The router does not add a contact with an incorrect value or with a number that the campaign already has. " +
			"It adds the other contacts. The refused field contains the contacts that the router did not add, and the reason for each. " +
			"A campaign must have 100000 contacts or fewer. " + serverSideOnly,
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The number of added contacts, and the refused contacts"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.addCampaignContacts))
	route.Delete("/agents/campaigns/{id}/contacts", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteCampaignContacts",
		Summary:     "Delete all contacts of a campaign",
		Description: "Deletes all contacts of a draft campaign. " +
			"If the campaign is not a draft, the response is a 409 with the code campaign_locked. " + serverSideOnly,
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The campaign has no contacts"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.deleteCampaignContacts))
	route.Get("/agents/campaigns/{id}/contacts/{contact_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCampaignContact",
		Summary:     "Get a contact of a campaign",
		Description: "Returns the contact with all its dials. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The contact"},
		},
		Errors: failures,
	}, s.getCampaignContact))
	route.Patch("/agents/campaigns/{id}/contacts/{contact_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateCampaignContact",
		Summary:     "Update a contact of a campaign",
		Description: "Updates only the fields that you set. A number without a country code uses the default_country of the campaign. " +
			"If a value is incorrect, the response is a 400. " +
			"If another contact of the campaign has the same number, the response is a 409 with the code contact_duplicate. " +
			"If the campaign is not a draft, the response is a 409 with the code campaign_locked: stop the contact instead. " +
			serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated contact"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.updateCampaignContact))
	route.Delete("/agents/campaigns/{id}/contacts/{contact_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteCampaignContact",
		Summary:     "Delete a contact of a campaign",
		Description: "Deletes the contact from a draft campaign. " +
			"If the campaign is not a draft, the response is a 409 with the code campaign_locked: stop the contact instead. " +
			serverSideOnly,
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The contact was deleted"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.deleteCampaignContact))
	route.Post("/agents/campaigns/{id}/contacts/{contact_id}/stop", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "stopCampaignContact",
		Summary:     "Stop a contact of a campaign",
		Description: "Stops the calls to the contact. A contact that waits for the next attempt gets the stage stopped now. " +
			"If a call to the contact is in progress, the call continues. " +
			"After the call, the contact gets the stage stopped, unless the call ended the sequence for the contact. " +
			"A contact with a finished sequence does not change. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The contact"},
		},
		Errors: failures,
	}, s.stopCampaignContact))
}

type listCampaignContactsRequest struct {
	Id     string       `path:"id" doc:"The ID of the campaign."`
	Limit  int          `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of contacts on the page. Defaults to 50."`
	Cursor string       `query:"cursor" doc:"The next_cursor value of the previous page. Set the same filters as for the previous page."`
	Stage  ContactStage `query:"stage" doc:"Only the contacts at this stage."`
	Number string       `query:"number" doc:"Only the contacts with a to_number that contains this text."`
}

type listCampaignContactsResponse struct {
	Body ContactPage
}

type addCampaignContactsRequest struct {
	Id   string `path:"id" doc:"The ID of the campaign."`
	Body AddContactsRequest
}

type addCampaignContactsResponse struct {
	Body AddContactsResponse
}

type campaignContactRequest struct {
	Id        string `path:"id" doc:"The ID of the campaign."`
	ContactId string `path:"contact_id" doc:"The ID of the contact."`
}

type updateCampaignContactRequest struct {
	Id        string `path:"id" doc:"The ID of the campaign."`
	ContactId string `path:"contact_id" doc:"The ID of the contact."`
	Body      ContactUpdateRequest
}

// ContactUpdateRequest is what changes about one contact. A field left out keeps its value.
type ContactUpdateRequest struct {
	ToNumber     *string           `json:"to_number,omitempty" doc:"The phone number of the contact, with or without a country code."`
	Variables    map[string]string `json:"variables,omitempty" doc:"The variables of the contact. They replace all current variables. The rules are the same as in addCampaignContacts."`
	TimeZone     *string           `json:"time_zone,omitempty" doc:"The IANA time zone of the contact. With an empty value, the router removes the time zone."`
	Instructions *string           `json:"instructions,omitempty" maxLength:"2000" doc:"Instructions for the agent for this contact. With an empty value, the router removes the instructions."`
}

type campaignContactResponse struct {
	Body Contact
}

// Contact is one person a campaign rings, and how far it has got with them.
type Contact struct {
	Id            string            `json:"id"`
	ToNumber      string            `json:"to_number" doc:"The phone number of the contact, in E.164 format."`
	Variables     map[string]string `json:"variables" nullable:"false" doc:"The values for the {{variable}} placeholders on the calls to the contact."`
	TimeZone      *string           `json:"time_zone,omitempty" doc:"The IANA time zone that was set for the contact."`
	Zone          string            `json:"zone" doc:"The IANA time zone of the calling hours for the contact. With the mode fixed, it is the fixed time zone of the campaign. With the mode contact, the router selects the first time zone that is set, in this order: time_zone, the time zone of the phone number, the fallback time zone of the campaign."`
	Stage         ContactStage      `json:"stage"`
	AttemptsMade  int               `json:"attempts_made" doc:"The number of attempts that placed one call or more."`
	AttemptsTotal int               `json:"attempts_total" doc:"The maximum number of attempts in the sequence."`
	NextAttemptAt *time.Time        `json:"next_attempt_at,omitempty" doc:"The time of the next attempt, for a contact at the stage enrolled."`
	Outcome       *string           `json:"outcome,omitempty" doc:"The ID of the outcome of the contact, after the sequence ends for the contact."`
	Converted     bool              `json:"converted" doc:"If true, the contact has a successful end."`
	Reason        *string           `json:"reason,omitempty" doc:"The reason for the stage rejected, failed or stopped."`
	CallId        *string           `json:"call_id,omitempty" doc:"The ID of the last call to the contact. Use it with the call operations."`
	CreatedAt     time.Time         `json:"created_at"`
	Attempts      []ContactAttempt  `json:"attempts,omitempty" doc:"All dials to the contact. The oldest dial is first. Only the operations that return one contact include it."`
}

func (*Contact) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["attempts_made"].Format = ""
	schema.Properties["attempts_total"].Format = ""
	return schema
}

// ContactAttempt is one dial made to a contact.
type ContactAttempt struct {
	Attempt     int          `json:"attempt" doc:"The number of the attempt in the sequence. The first attempt is 1."`
	Dial        int          `json:"dial" doc:"The number of the call in the attempt. It is 2 for the second call of a double dial."`
	CallId      *string      `json:"call_id,omitempty"`
	Result      string       `json:"result" doc:"The result of the dial. With invalid_number, refused, deferred or paused, the router placed no call. With not_placed, the router stopped before it placed the call. With dial_failed, the dial failed before the phone rang, and the router tries again soon. With voicemail, an answering machine took the call. For other calls, it is empty. The call_outcome field shows how the call ended."`
	CallOutcome *CallOutcome `json:"call_outcome,omitempty" doc:"How the call of the dial ended. It is absent while the call is in progress and for a dial with no call."`
	Outcome     *string      `json:"outcome,omitempty" doc:"The outcome of an answered call. With no_response, only the agent spoke."`
	StartedAt   time.Time    `json:"started_at"`
	EndedAt     *time.Time   `json:"ended_at,omitempty"`
}

func (*ContactAttempt) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["attempt"].Format = ""
	schema.Properties["dial"].Format = ""
	return schema
}

// ContactStage is where a contact is in the campaign.
type ContactStage string

const (
	ContactStageEnrolled   ContactStage = "enrolled"
	ContactStageInProgress ContactStage = "in_progress"
	ContactStageCompleted  ContactStage = "completed"
	ContactStageRejected   ContactStage = "rejected"
	ContactStageStopped    ContactStage = "stopped"
	ContactStageFailed     ContactStage = "failed"
)

func (ContactStage) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ContactStage", "The stage of a contact. "+
		"With enrolled, the contact waits for a call. "+
		"With in_progress, a call to the contact is in progress, or the router selects the outcome of the call. "+
		"With completed, the sequence ended for the contact. "+
		"With rejected, the router refused the contact before any call. "+
		"With stopped, the calls to the contact were stopped. "+
		"With failed, the router could not make a call.",
		string(ContactStageEnrolled), string(ContactStageInProgress), string(ContactStageCompleted),
		string(ContactStageRejected), string(ContactStageStopped), string(ContactStageFailed))
}

// ContactPage is one page of a campaign's contacts.
type ContactPage struct {
	Items      []Contact `json:"items" nullable:"false"`
	HasMore    bool      `json:"has_more"`
	NextCursor *string   `json:"next_cursor,omitempty" doc:"The value to set as cursor for the next page. It is absent on the last page."`
}

// AddContactsRequest is people to add to a draft.
type AddContactsRequest struct {
	DefaultCountry *string        `json:"default_country,omitempty" doc:"The ISO 3166-1 alpha-2 code of the country for numbers without a country code. By default, the router uses the default_country of the campaign, or \"US\" if it is empty."`
	Contacts       []ContactInput `json:"contacts" nullable:"false" minItems:"1" maxItems:"1000" doc:"The contacts to add."`
}

// ContactInput is one person to ring.
type ContactInput struct {
	ToNumber     string            `json:"to_number" doc:"The phone number of the contact, with or without a country code."`
	Variables    map[string]string `json:"variables,omitempty" doc:"The values for the {{variable}} placeholders. A name must start with a lowercase letter, have only lowercase letters, digits and underscores, and have 64 characters or fewer. The map must have 50 items or fewer. Each value must have 1000 characters or fewer and no line breaks."`
	TimeZone     *string           `json:"time_zone,omitempty" doc:"The IANA time zone of the contact. With the time zone mode contact, the router uses it before the time zone of the phone number."`
	Instructions *string           `json:"instructions,omitempty" maxLength:"2000" doc:"Instructions for the agent for this contact, added to the instructions of the agent config. If one value has more than 2000 characters, the response is a 400. The router adds no contacts."`
}

// AddContactsResponse is how many people were added, and which were not.
type AddContactsResponse struct {
	Added   int              `json:"added"`
	Refused []RefusedContact `json:"refused" nullable:"false" doc:"The contacts that the router did not add, in the order of the request."`
}

func (*AddContactsResponse) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["added"].Format = ""
	return schema
}

// RefusedContact is a row that was not added, and why.
type RefusedContact struct {
	Index    int           `json:"index" doc:"The index of the contact in the contacts of the request. The first index is 0."`
	ToNumber string        `json:"to_number" doc:"The number from the request. The router does not change its format."`
	Reason   RefusedReason `json:"reason"`
}

func (*RefusedContact) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["index"].Format = ""
	return schema
}

// RefusedReason is why a contact was not added.
type RefusedReason string

const (
	RefusedReasonInvalidNumber   RefusedReason = "invalid_number"
	RefusedReasonDuplicate       RefusedReason = "duplicate"
	RefusedReasonInvalidVariable RefusedReason = "invalid_variable"
	RefusedReasonInvalidTimeZone RefusedReason = "invalid_time_zone"
)

// refusedFields maps each refusal reason of contactFrom to the contact field that the reason is
// about.
var refusedFields = map[RefusedReason]string{
	RefusedReasonInvalidNumber:   "to_number",
	RefusedReasonInvalidVariable: "variables",
	RefusedReasonInvalidTimeZone: "time_zone",
}

func (RefusedReason) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "RefusedReason", "Why the router did not add a contact. "+
		"With invalid_number, the router cannot read the number. "+
		"With duplicate, the campaign or the request already has the number. "+
		"With invalid_variable, the contact has more than 50 variables, a variable name with an incorrect format, "+
		"or a value that is too long or has a line break. "+
		"With invalid_time_zone, the time zone is not an IANA time zone.",
		string(RefusedReasonInvalidNumber), string(RefusedReasonDuplicate),
		string(RefusedReasonInvalidVariable), string(RefusedReasonInvalidTimeZone))
}
