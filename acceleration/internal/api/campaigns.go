package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/campaign"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoCampaigns is what the campaign paths say on a deployment that cannot run one. A
// campaign is a phone call, a conversation and a row, so it needs all three.
var (
	errNoCampaigns    = notConfigured("campaigns", "this deployment cannot run campaigns")
	errCampaignLocked = APIError{
		Type: ErrorTypeConflict, Code: codeCampaignLocked,
		Message: "the campaign is not a draft: only name, from_number and concurrency can change",
	}
	errConsentRequired = APIError{
		Type: ErrorTypeInvalidRequest, Code: codeConsentRequired,
		Message: "consent must be true",
	}
)

// campaignNotFound is the error for a campaign that the customer does not have.
func campaignNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the campaign with ID %q does not exist", quote.Value(id)))
}

// campaignNotReady is a launch refused for what the campaign still lacks.
func campaignNotReady(message string) APIError {
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeCampaignNotReady, Message: message}
}

// campaignInState is a move the campaign's state does not allow, such as resuming a running one.
func campaignInState(id, state, move string) APIError {
	return APIError{Type: ErrorTypeConflict, Code: codeCampaignLocked,
		Message: fmt.Sprintf("the campaign with ID %q cannot be %s when it is %s", quote.Value(id), move, state)}
}

// launchSkew is how far in the past a start_at may be and still mean now: the clock of whoever
// picked it is not the router's.
const launchSkew = time.Minute

const defaultCampaignPage = 50

// listCampaigns returns a page of the calling customer's campaigns, newest first.
func (s *Server) listCampaigns(ctx context.Context, request *listCampaignsRequest) (*listCampaignsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCampaigns
	}
	after, err := decodeCursor[store.CreatedPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}

	limit := cmp.Or(request.Limit, defaultCampaignPage)
	found, err := s.store.Campaigns.Select(ctx, customerID, store.CampaignFilter{State: string(request.State), Limit: limit + 1, After: after})
	if err != nil {
		return nil, err
	}
	kept, more := page(found, limit)
	items, err := s.loadCampaigns(ctx, kept)
	if err != nil {
		return nil, err
	}
	rendered := CampaignPage{Items: items, HasMore: more}
	if more {
		last := kept[len(kept)-1]
		rendered.NextCursor = encodeCursor(store.CreatedPosition{At: last.CreatedAt, ID: last.ID})
	}
	return &listCampaignsResponse{Body: rendered}, nil
}

// createCampaign makes a draft. What it leaves out is defaulted, so the draft can be filled in
// a piece at a time.
func (s *Server) createCampaign(ctx context.Context, request *createCampaignRequest) (*campaignResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCampaigns
	}
	body := request.Body
	name := strings.TrimSpace(value(body.Name))
	if from := value(body.FromNumber); from != "" {
		if err := s.holdsNumber(ctx, customerID, from); err != nil {
			return nil, err
		}
	}
	configID, sequence, err := s.configAndSequence(ctx, customerID, body, "", campaign.DefaultSequence(""))
	if err != nil {
		return nil, err
	}
	if sequence == nil {
		sequence, _ = json.Marshal(campaign.DefaultSequence(""))
	}
	hours, err := parseCallingHours(body.CallingHours)
	if err != nil {
		return nil, err
	}
	if hours == nil {
		hours, _ = json.Marshal(campaign.DefaultCallingHours())
	}

	// Launching names who owns the calls; until then the rows name who made it.
	maker := routing.AttributionFrom(ctx)
	created := store.Campaign{
		CustomerID:      customerID,
		Name:            name,
		Type:            string(cmp.Or(value(body.Type), CampaignTypeStandard)),
		ConfigID:        value(configID),
		FromNumber:      value(body.FromNumber),
		DefaultCountry:  value(body.DefaultCountry),
		Concurrency:     value(body.Concurrency),
		Sequence:        sequence,
		CallingHours:    hours,
		APIKey:          maker.APIKey,
		UserID:          maker.UserID,
		UsageCategories: maker.UsageCategories,
	}
	if body.Tags != nil {
		created.Tags = *body.Tags
	}
	if err := s.store.Campaigns.Insert(ctx, &created); err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, created)
}

// getCampaign returns one campaign.
func (s *Server) getCampaign(ctx context.Context, request *campaignRequest) (*campaignResponse, error) {
	_, found, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, found)
}

// campaign reads one of the calling customer's campaigns.
func (s *Server) campaign(ctx context.Context, id string) (string, store.Campaign, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return "", store.Campaign{}, errMissingCustomer
	}
	if s.store == nil {
		return "", store.Campaign{}, errNoCampaigns
	}
	found, err := s.store.Campaigns.Get(ctx, customerID, id)
	if errors.Is(err, store.ErrNoCampaign) {
		return "", store.Campaign{}, campaignNotFound(id)
	}
	if err != nil {
		return "", store.Campaign{}, err
	}
	return customerID, found, nil
}

// configAndSequence is the config and the sequence a request leaves a campaign with, nil for
// one it leaves as it is. The step rings with the campaign's config, so setting either one
// sets both.
func (s *Server) configAndSequence(ctx context.Context, customerID string, body CampaignRequest, configID string, current campaign.Sequence) (*string, json.RawMessage, error) {
	var sequence *campaign.Sequence
	if body.Sequence != nil {
		parsed, err := parseCampaignSequence(*body.Sequence)
		if err != nil {
			return nil, nil, err
		}
		sequence = &parsed
	}

	config := body.ConfigId
	switch {
	case config != nil && sequence != nil:
		if sequence.First().ConfigID != *config {
			return nil, nil, invalidRequest("config_id must be the same as the config_id of the step in sequence")
		}
	case config != nil:
		changed := current
		changed.Steps = slices.Clone(current.Steps)
		if len(changed.Steps) > 0 {
			changed.Steps[0].ConfigID = *config
		}
		sequence = &changed
	case sequence != nil:
		stepConfig := sequence.First().ConfigID
		config = &stepConfig
	default:
		return nil, nil, nil
	}

	// A campaign that names a config nobody has would fail one call at a time, at whatever
	// hour it was launched.
	if *config != "" && *config != configID {
		_, err := s.store.AgentConfigs.Get(ctx, customerID, *config)
		if errors.Is(err, store.ErrNoAgentConfig) {
			return nil, nil, errUnknownConfig
		}
		if err != nil {
			return nil, nil, err
		}
	}
	raw, err := json.Marshal(sequence)
	if err != nil {
		return nil, nil, stack.Wrap(fmt.Errorf("api: campaign sequence: %w", err))
	}
	return config, raw, nil
}

// parseCampaignSequence reads a sequence sent on the wire as a draft may hold it.
func parseCampaignSequence(sent CampaignSequence) (campaign.Sequence, error) {
	raw, err := json.Marshal(sent)
	if err != nil {
		return campaign.Sequence{}, stack.Wrap(fmt.Errorf("api: campaign sequence: %w", err))
	}
	sequence, err := campaign.ParseSequence(raw)
	if err != nil {
		return campaign.Sequence{}, stack.Wrap(fmt.Errorf("api: campaign sequence: %w", err))
	}
	if err := sequence.Validate(); err != nil {
		return campaign.Sequence{}, invalidRequest(err.Error())
	}
	return sequence, nil
}

// parseCallingHours reads calling hours sent on the wire, nil when none were.
func parseCallingHours(sent *CallingHours) (json.RawMessage, error) {
	if sent == nil {
		return nil, nil
	}
	raw, err := json.Marshal(sent)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: calling hours: %w", err))
	}
	hours, err := campaign.ParseCallingHours(raw)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: calling hours: %w", err))
	}
	if err := hours.Validate(); err != nil {
		return nil, invalidRequest(err.Error())
	}
	raw, err = json.Marshal(hours)
	if err != nil {
		return nil, stack.Wrap(fmt.Errorf("api: calling hours: %w", err))
	}
	return raw, nil
}

// campaignAnswer renders one campaign with its counts.
func (s *Server) campaignAnswer(ctx context.Context, found store.Campaign) (*campaignResponse, error) {
	rendered, err := s.loadCampaigns(ctx, []store.Campaign{found})
	if err != nil {
		return nil, err
	}
	return &campaignResponse{Body: rendered[0]}, nil
}

// loadCampaigns renders campaigns for the wire, counting the contacts of all of them at once.
func (s *Server) loadCampaigns(ctx context.Context, campaigns []store.Campaign) ([]Campaign, error) {
	ids := make([]string, 0, len(campaigns))
	for _, one := range campaigns {
		ids = append(ids, one.ID)
	}
	stages, err := s.store.CampaignContacts.Stages(ctx, ids)
	if err != nil {
		return nil, err
	}
	totals, err := s.store.Campaigns.Totals(ctx, ids)
	if err != nil {
		return nil, err
	}

	rendered := make([]Campaign, 0, len(campaigns))
	for _, one := range campaigns {
		item, err := toCampaign(one, stages[one.ID], totals[one.ID])
		if err != nil {
			return nil, err
		}
		rendered = append(rendered, item)
	}
	return rendered, nil
}

// toCampaign renders a campaign with its contacts counted by stage.
func toCampaign(found store.Campaign, stages map[string]int, totals store.CampaignTotal) (Campaign, error) {
	rendered := Campaign{
		Id:             found.ID,
		Name:           found.Name,
		Type:           CampaignType(found.Type),
		State:          CampaignState(found.State),
		ConfigId:       found.ConfigID,
		FromNumber:     found.FromNumber,
		DefaultCountry: found.DefaultCountry,
		Concurrency:    found.Concurrency,
		Tags:           found.Tags,
		PausedReason:   optional(found.PausedReason),
		StartAt:        found.StartAt,
		LaunchedAt:     found.LaunchedAt,
		StartedAt:      found.StartedAt,
		StoppedAt:      found.StoppedAt,
		CompletedAt:    found.FinishedAt,
		CreatedAt:      found.CreatedAt,
		Contacts: ContactCounts{
			Enrolled:   stages[store.Enrolled],
			InProgress: stages[store.InProgress],
			Completed:  stages[store.ContactCompleted],
			Rejected:   stages[store.Rejected],
			Stopped:    stages[store.ContactStopped],
			Failed:     stages[store.Failed],
			Dialed:     totals.Dialed,
			Converted:  totals.Converted,
		},
	}
	if rendered.Tags == nil {
		rendered.Tags = map[string]string{}
	}
	for _, count := range stages {
		rendered.Contacts.Total += count
	}
	if err := json.Unmarshal(found.Sequence, &rendered.Sequence); err != nil {
		return Campaign{}, stack.Wrap(fmt.Errorf("api: campaign %s sequence: %w", found.ID, err))
	}
	if err := json.Unmarshal(found.CallingHours, &rendered.CallingHours); err != nil {
		return Campaign{}, stack.Wrap(fmt.Errorf("api: campaign %s calling hours: %w", found.ID, err))
	}
	return rendered, nil
}

// updateCampaign changes what a request sends. Once launched, only the name, number and
// concurrency may change; the rest may be sent back as it is.
func (s *Server) updateCampaign(ctx context.Context, request *updateCampaignRequest) (*campaignResponse, error) {
	customerID, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	body := request.Body
	if body.Type != nil && string(*body.Type) != current.Type {
		return nil, invalidRequest(fmt.Sprintf("the type of the campaign with ID %q cannot change", quote.Value(current.ID)))
	}

	changes := store.CampaignChanges{
		FromNumber: body.FromNumber, DefaultCountry: body.DefaultCountry, Concurrency: body.Concurrency,
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		changes.Name = &name
	}
	// A launched campaign rings from its number: one it cannot call from refuses every call,
	// and each contact runs out of attempts without anybody being rung.
	if from := body.FromNumber; from != nil && *from != current.FromNumber {
		if *from == "" && current.State != store.Draft {
			return nil, invalidRequest("from_number cannot be empty when the campaign is not a draft")
		}
		if *from != "" {
			if err := s.holdsNumber(ctx, customerID, *from); err != nil {
				return nil, err
			}
		}
	}
	sequence, err := campaign.ParseSequence(current.Sequence)
	if err != nil {
		return nil, stack.Wrap(err)
	}
	changes.ConfigID, changes.Sequence, err = s.configAndSequence(ctx, customerID, body, current.ConfigID, sequence)
	if err != nil {
		return nil, err
	}
	if changes.CallingHours, err = parseCallingHours(body.CallingHours); err != nil {
		return nil, err
	}
	if body.Tags != nil {
		changes.Tags = *body.Tags
	}

	updated, err := s.store.Campaigns.Update(ctx, customerID, current.ID, changes)
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, errCampaignLocked
	}
	if err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, updated)
}

// deleteCampaign removes a campaign that is not ringing anybody, with its contacts.
func (s *Server) deleteCampaign(ctx context.Context, request *campaignRequest) (*struct{}, error) {
	customerID, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	err = s.store.Campaigns.Delete(ctx, customerID, current.ID)
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, campaignInState(current.ID, current.State, "deleted")
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// launchCampaign takes a draft out of draft, once everything it needs to ring people is there
// and the customer has said the people on it agreed to be called.
func (s *Server) launchCampaign(ctx context.Context, request *launchCampaignRequest) (*campaignResponse, error) {
	customerID, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	if s.phone == nil {
		return nil, errNoCampaigns
	}
	if current.State != store.Draft {
		return nil, campaignInState(current.ID, current.State, "launched")
	}
	if !request.Body.Consent {
		return nil, errConsentRequired
	}

	now := time.Now().UTC()
	start := now
	if at := request.Body.StartAt; at != nil {
		if at.Before(now.Add(-launchSkew)) {
			return nil, campaignNotReady("start_at is in the past: remove start_at to start now")
		}
		start = at.UTC()
	}
	if err := s.readyToLaunch(ctx, customerID, current); err != nil {
		return nil, err
	}
	if err := s.mayCall(ctx, customerID); err != nil {
		return nil, err
	}

	// The calls it places later, by no request, are owned by whoever launched it.
	launcher := routing.AttributionFrom(ctx)
	launched, err := s.store.Campaigns.Launch(ctx, customerID, current.ID, store.Launch{
		StartAt: start, Now: now,
		APIKey: launcher.APIKey, UserID: launcher.UserID, UsageCategories: launcher.UsageCategories,
	})
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, errCampaignLocked
	}
	if err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, launched)
}

// readyToLaunch says what a draft still lacks before it can ring anybody, the first thing it
// finds.
func (s *Server) readyToLaunch(ctx context.Context, customerID string, draft store.Campaign) error {
	contacts, err := s.store.CampaignContacts.Select(ctx, draft.ID, store.ContactFilter{Limit: 1})
	if err != nil {
		return err
	}
	// An auto-enroll campaign is given its people as they are found, after it launched.
	if len(contacts) == 0 && draft.Type != store.AutoEnroll {
		return campaignNotReady(fmt.Sprintf("the campaign with ID %q has no contacts: add contacts first", quote.Value(draft.ID)))
	}
	if draft.FromNumber == "" {
		return campaignNotReady(fmt.Sprintf("the campaign with ID %q has no from_number: set from_number first", quote.Value(draft.ID)))
	}
	_, err = s.store.PhoneNumbers.GetByE164(ctx, customerID, draft.FromNumber)
	if isNumberNotHeld(err) {
		return campaignNotReady(fmt.Sprintf("the phone number %q is not one of the phone numbers of this app", quote.Value(draft.FromNumber)))
	}
	if err != nil {
		return err
	}
	if draft.ConfigID == "" {
		return campaignNotReady(fmt.Sprintf("the campaign with ID %q has no agent config: set config_id first", quote.Value(draft.ID)))
	}
	config, err := s.store.AgentConfigs.Get(ctx, customerID, draft.ConfigID)
	if errors.Is(err, store.ErrNoAgentConfig) {
		return campaignNotReady(fmt.Sprintf("the agent config with ID %q does not exist: set another config_id", quote.Value(draft.ConfigID)))
	}
	if err != nil {
		return err
	}

	sequence, err := campaign.ParseSequence(draft.Sequence)
	if err != nil {
		return stack.Wrap(err)
	}
	if err := sequence.Ready(); err != nil {
		return campaignNotReady(err.Error())
	}
	if sequence.First().Voicemail.Action == campaign.VoicemailLeaveMessage && session.FromConfig(config).Native() {
		return campaignNotReady(`with a speech-to-speech model, the agent cannot leave a voicemail message: set voicemail.action to "off" or "hang_up"`)
	}
	hours, err := campaign.ParseCallingHours(draft.CallingHours)
	if err != nil {
		return stack.Wrap(err)
	}
	if err := hours.Validate(); err != nil {
		return campaignNotReady(err.Error())
	}
	return nil
}

// mayCall refuses a customer who may not place calls now, as each call would be refused.
func (s *Server) mayCall(ctx context.Context, customerID string) error {
	err := s.phone.Suspended(ctx, customerID)
	if err == nil {
		err = s.phone.Admit(ctx, customerID)
	}
	if errors.Is(err, phone.ErrSuspended) {
		return errTelephonySuspended
	}
	if answer, refused := moneyError(err); refused {
		return answer
	}
	return err
}

// holdsNumber refuses a number the app does not hold, which no call can be placed from.
func (s *Server) holdsNumber(ctx context.Context, customerID, e164 string) error {
	_, err := s.store.PhoneNumbers.GetByE164(ctx, customerID, e164)
	if isNumberNotHeld(err) {
		return invalidRequest(fmt.Sprintf("the phone number %q is not one of the phone numbers of this app", quote.Value(e164)))
	}
	return err
}

// pauseCampaign stops ringing anybody new. The calls already happening are left to finish.
func (s *Server) pauseCampaign(ctx context.Context, request *campaignRequest) (*campaignResponse, error) {
	return s.moveCampaign(ctx, request.Id, "paused", func(customerID string, current store.Campaign) error {
		return s.store.Campaigns.Pause(ctx, customerID, current.ID, "")
	})
}

// resumeCampaign rings people again, from whoever is left, once the customer may place calls.
func (s *Server) resumeCampaign(ctx context.Context, request *campaignRequest) (*campaignResponse, error) {
	if s.phone == nil {
		return nil, errNoCampaigns
	}
	return s.moveCampaign(ctx, request.Id, "resumed", func(customerID string, current store.Campaign) error {
		if current.State != store.Paused {
			return campaignInState(current.ID, current.State, "resumed")
		}
		// A launched campaign's config cannot change, so one deleted since leaves it nothing to
		// ring with: the dialer would pause it again at its first call.
		_, err := s.store.AgentConfigs.Get(ctx, customerID, current.ConfigID)
		if errors.Is(err, store.ErrNoAgentConfig) {
			return campaignNotReady(fmt.Sprintf("the agent config with ID %q does not exist: duplicate the campaign, then set another config_id",
				quote.Value(current.ConfigID)))
		}
		if err != nil {
			return err
		}
		if err := s.mayCall(ctx, customerID); err != nil {
			return err
		}
		return s.store.Campaigns.Resume(ctx, customerID, current.ID)
	})
}

// stopCampaign ends a campaign for good. Nobody waiting is rung; calls in progress finish.
func (s *Server) stopCampaign(ctx context.Context, request *campaignRequest) (*campaignResponse, error) {
	return s.moveCampaign(ctx, request.Id, "stopped", func(customerID string, current store.Campaign) error {
		return s.store.Campaigns.Stop(ctx, customerID, current.ID, time.Now().UTC())
	})
}

// moveCampaign moves a campaign to another state and returns it there.
func (s *Server) moveCampaign(ctx context.Context, id, move string, apply func(customerID string, current store.Campaign) error) (*campaignResponse, error) {
	customerID, current, err := s.campaign(ctx, id)
	if err != nil {
		return nil, err
	}
	err = apply(customerID, current)
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, campaignInState(current.ID, current.State, move)
	}
	if err != nil {
		return nil, err
	}
	moved, err := s.store.Campaigns.Get(ctx, customerID, current.ID)
	if err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, moved)
}

// duplicateCampaign makes a draft with a campaign's settings and, as asked, its contacts.
func (s *Server) duplicateCampaign(ctx context.Context, request *duplicateCampaignRequest) (*campaignResponse, error) {
	customerID, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	copied, err := s.store.Campaigns.Duplicate(ctx, customerID, current.ID, request.Body.Contacts)
	if errors.Is(err, store.ErrCampaignLocked) {
		return nil, APIError{Type: ErrorTypeConflict, Code: codeCampaignLocked,
			Message: fmt.Sprintf(`the campaign with ID %q is not stopped or completed: set contacts to "none" or "all"`, quote.Value(current.ID))}
	}
	if err != nil {
		return nil, err
	}
	return s.campaignAnswer(ctx, copied)
}

// getCampaignAnalytics is how a campaign's calls went.
func (s *Server) getCampaignAnalytics(ctx context.Context, request *campaignRequest) (*campaignAnalyticsResponse, error) {
	_, current, err := s.campaign(ctx, request.Id)
	if err != nil {
		return nil, err
	}
	counted, err := s.store.Campaigns.Analytics(ctx, current.ID)
	if err != nil {
		return nil, err
	}
	rendered := CampaignAnalytics{
		Dialed: counted.Dialed, Connected: counted.Connected, Converted: counted.Converted,
		Outcomes: counted.Outcomes, CallOutcomes: counted.CallOutcomes, DialsPerDay: make([]CampaignDialDay, 0, len(counted.Days)),
	}
	if counted.Dialed > 0 {
		rendered.ConversionRate = float64(counted.Converted) / float64(counted.Dialed)
	}
	for _, day := range counted.Days {
		rendered.DialsPerDay = append(rendered.DialsPerDay, CampaignDialDay{
			Date: day.Day.Format(time.DateOnly), Dials: day.Dials, Answered: day.Answered, Voicemail: day.Voicemail,
		})
	}
	return &campaignAnalyticsResponse{Body: rendered}, nil
}

// serverSideOnly closes the description of every campaign operation.
const serverSideOnly = "A client device cannot call it."

// registerCampaigns declares the operations served in campaigns.go.
func (s *Server) registerCampaigns(route *apirouting.Router) {
	failures := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}
	route.Get("/agents/campaigns", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listCampaigns",
		Summary:     "List the campaigns",
		Description: "Lists your campaigns. The newest campaign is first. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "A page of campaigns"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listCampaigns))
	route.Post("/agents/campaigns", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createCampaign",
		Summary:     "Create a campaign",
		Description: "Creates a campaign in the state draft. A campaign calls a list of contacts with one agent config. " +
			"A field that you do not set gets its default value. Add contacts, then launch the campaign. " + serverSideOnly,
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The campaign"},
		},
		Errors: failures,
	}, s.createCampaign))
	route.Get("/agents/campaigns/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCampaign",
		Summary:     "Get a campaign",
		Description: "Returns the campaign, with the number of its contacts at each stage. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The campaign"},
		},
		Errors: failures,
	}, s.getCampaign))
	route.Patch("/agents/campaigns/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateCampaign",
		Summary:     "Update a campaign",
		Description: "Updates only the fields that you set. If the campaign is not a draft, only name, from_number and " +
			"concurrency can change. If you set another field to a different value, the response is a 409. " +
			"If you set a different type, the response is a 400. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The updated campaign"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.updateCampaign))
	route.Delete("/agents/campaigns/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteCampaign",
		Summary:     "Delete a campaign",
		Description: "Deletes the campaign and its contacts. The router does not delete the calls of the campaign. " +
			"If the campaign is not a draft, stopped or completed, the response is a 409. " + serverSideOnly,
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The campaign was deleted"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.deleteCampaign))
	route.Post("/agents/campaigns/{id}/launch", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "launchCampaign",
		Summary:     "Launch a campaign",
		Description: "Launches a draft campaign. The router records your consent, and the campaign calls its contacts from start_at. " +
			"If the campaign is not ready, the response is a 400 with the code campaign_not_ready. " +
			"A standard campaign must have contacts. Each campaign must have from_number, an agent config and a complete sequence. " +
			"If the organization cannot place calls now, the response has the same error as a call that it cannot place. " +
			"Contacts that opted out of calls get the stage rejected and get no call. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The campaign, in the state scheduled or running"},
		},
		Errors: append(failures, http.StatusPaymentRequired, http.StatusConflict, http.StatusTooManyRequests, http.StatusServiceUnavailable),
	}, s.launchCampaign))
	route.Post("/agents/campaigns/{id}/pause", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "pauseCampaign",
		Summary:     "Pause a campaign",
		Description: "Pauses a running or scheduled campaign. The campaign starts no new calls. Calls in progress continue. " +
			"A paused campaign does not start at start_at. " +
			"If the campaign is not running or scheduled, the response is a 409. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The paused campaign"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.pauseCampaign))
	route.Post("/agents/campaigns/{id}/resume", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "resumeCampaign",
		Summary:     "Resume a campaign",
		Description: "Resumes a paused campaign. The campaign continues with the contacts that are left, and paused_reason is cleared. " +
			"If a refused call made the router pause the campaign, the router calls the contact of that call again. " +
			"If start_at is in the future, the campaign goes to the state scheduled. " +
			"If the campaign is not paused, the response is a 409. " +
			"If the agent config of the campaign does not exist, the response is a 400 with the code campaign_not_ready. " +
			"If the organization cannot place calls now, the response has the same error as a call that it cannot place. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The campaign, in the state running or scheduled"},
		},
		Errors: append(failures, http.StatusPaymentRequired, http.StatusConflict, http.StatusTooManyRequests, http.StatusServiceUnavailable),
	}, s.resumeCampaign))
	route.Post("/agents/campaigns/{id}/stop", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "stopCampaign",
		Summary:     "Stop a campaign",
		Description: "Stops the campaign. The campaign calls no more contacts, and you cannot resume it. Calls in progress continue. " +
			"If the campaign is not scheduled, running or paused, the response is a 409. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The stopped campaign"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.stopCampaign))
	route.Post("/agents/campaigns/{id}/duplicate", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "duplicateCampaign",
		Summary:     "Duplicate a campaign",
		Description: "Creates a draft campaign with the settings of the campaign. Set contacts to select the contacts " +
			"that the new campaign gets. The copied contacts have no attempts. " + serverSideOnly,
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new draft campaign"},
		},
		Errors: append(failures, http.StatusConflict),
	}, s.duplicateCampaign))
	route.Get("/agents/campaigns/{id}/analytics", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCampaignAnalytics",
		Summary:     "Get the analytics of a campaign",
		Description: "Returns the results of the calls of the campaign. The values of dialed, connected and converted are numbers of contacts. " +
			"A dial is one placed call: answered, not answered, taken by an answering machine, or in progress. " + serverSideOnly,
		Responses: map[string]*huma.Response{
			"200": {Description: "The analytics of the campaign"},
		},
		Errors: failures,
	}, s.getCampaignAnalytics))
}

type listCampaignsRequest struct {
	State  CampaignState `query:"state" doc:"Only the campaigns in this state."`
	Limit  int           `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of campaigns on the page. Defaults to 50."`
	Cursor string        `query:"cursor" doc:"The next_cursor value of the previous page. Set the same state as for the previous page."`
}

type listCampaignsResponse struct {
	Body CampaignPage
}

type createCampaignRequest struct {
	Body CampaignRequest
}

// Resolve requires a non-blank name when creating a campaign.
func (r *createCampaignRequest) Resolve(_ huma.Context) []error {
	return problems(blankProblem(&huma.PathBuffer{}, "body.name", value(r.Body.Name), "must not be empty"))
}

type campaignRequest struct {
	Id string `path:"id" doc:"The ID of the campaign."`
}

type campaignResponse struct {
	Body Campaign
}

type updateCampaignRequest struct {
	Id   string `path:"id" doc:"The ID of the campaign."`
	Body CampaignRequest
}

type launchCampaignRequest struct {
	Id   string `path:"id" doc:"The ID of the campaign."`
	Body LaunchCampaignRequest
}

type duplicateCampaignRequest struct {
	Id   string `path:"id" doc:"The ID of the campaign."`
	Body DuplicateCampaignRequest
}

type campaignAnalyticsResponse struct {
	Body CampaignAnalytics
}

// LaunchCampaignRequest is when a campaign starts ringing, and the customer's word that it may.
type LaunchCampaignRequest struct {
	StartAt *time.Time `json:"start_at,omitempty" doc:"The time when the campaign starts to call. The campaign starts now by default. It must be in the future or 1 minute or less in the past."`
	Consent bool       `json:"consent" doc:"Your statement that the contacts agreed to the calls. It must be true. The router records it with the time."`
}

// DuplicateCampaignRequest is which contacts a copy of a campaign takes.
type DuplicateCampaignRequest struct {
	Contacts string `json:"contacts" enum:"none,all,not_contacted" doc:"The contacts that the new campaign gets. With none, it gets no contacts. With all, it gets all contacts. With not_contacted, it gets the contacts that got no call. You can set not_contacted only for a stopped or completed campaign."`
}

// CampaignAnalytics is how a campaign's calls went.
type CampaignAnalytics struct {
	Dialed         int               `json:"dialed" doc:"The number of contacts that got one call or more."`
	Connected      int               `json:"connected" doc:"The number of contacts that answered one call or more and spoke."`
	Converted      int               `json:"converted" doc:"The number of contacts with a successful end."`
	ConversionRate float64           `json:"conversion_rate" doc:"The share of dialed contacts that converted, from 0 to 1. It is 0 if dialed is 0."`
	Outcomes       map[string]int    `json:"outcomes" nullable:"false" doc:"The number of finished contacts for each outcome ID, including no_response."`
	CallOutcomes   map[string]int    `json:"call_outcomes" nullable:"false" doc:"The number of ended calls for each call outcome. A call that an answering machine took has the outcome completed."`
	DialsPerDay    []CampaignDialDay `json:"dials_per_day" nullable:"false" doc:"The calls for each day with one call or more. The oldest day is first."`
}

// CampaignDialDay is the calls placed on one UTC day.
type CampaignDialDay struct {
	Date      string `json:"date" format:"date" doc:"The day, in UTC, in the format YYYY-MM-DD."`
	Dials     int    `json:"dials" doc:"The number of placed calls, including calls that an answering machine took."`
	Answered  int    `json:"answered" doc:"The number of calls that a person answered and spoke in."`
	Voicemail int    `json:"voicemail" doc:"The number of calls that an answering machine took."`
}

// Campaign is a list of people to ring with one agent, and how.
type Campaign struct {
	Id             string            `json:"id"`
	Name           string            `json:"name"`
	Type           CampaignType      `json:"type"`
	State          CampaignState     `json:"state"`
	ConfigId       string            `json:"config_id" doc:"The ID of the agent config for the calls. It is the same as the config_id of the step in sequence."`
	FromNumber     string            `json:"from_number" doc:"The phone number of the app that the campaign calls from. The contacts see this number."`
	DefaultCountry string            `json:"default_country" doc:"The ISO 3166-1 alpha-2 code of the country for contact numbers without a country code. If it is empty, the router uses \"US\"."`
	Concurrency    int               `json:"concurrency" doc:"The maximum number of calls of the campaign at the same time."`
	Sequence       CampaignSequence  `json:"sequence"`
	CallingHours   CallingHours      `json:"calling_hours"`
	Tags           map[string]string `json:"tags" nullable:"false"`
	PausedReason   *string           `json:"paused_reason,omitempty" doc:"The code of the refusal that made the router pause the campaign. It is absent if the campaign is not paused or if you paused it."`
	StartAt        *time.Time        `json:"start_at,omitempty" doc:"The time when the campaign starts to call, as set at launch."`
	LaunchedAt     *time.Time        `json:"launched_at,omitempty"`
	StartedAt      *time.Time        `json:"started_at,omitempty" doc:"The time when the campaign first went to the state running."`
	StoppedAt      *time.Time        `json:"stopped_at,omitempty"`
	CompletedAt    *time.Time        `json:"completed_at,omitempty" doc:"The time when the campaign had no more contacts to call."`
	CreatedAt      time.Time         `json:"created_at"`
	Contacts       ContactCounts     `json:"contacts"`
}

func (*Campaign) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A campaign calls a list of contacts with one agent config. " +
		"Examples of paused_reason: \"telephony_suspended\", \"account_suspended\", \"insufficient_credits\", " +
		"\"system_limit_reached\", \"spend_limit_reached\", \"user_limit_reached\", \"spend_check_unavailable\". " +
		"With stream_app_disconnected or stream_app_moved, the Stream app was disconnected or moved. " +
		"With config_missing, the agent config was deleted. " +
		"With session_refused, a session of the agent config cannot start. " +
		"With voicemail_needs_exact_words, the step leaves a voicemail message. The agent config changed to speech-to-speech."
	schema.Properties["concurrency"].Format = ""
	return schema
}

// CampaignType is what a campaign rings: standard rings the contacts it was given, auto_enroll
// also those added after it launched.
type CampaignType string

const (
	CampaignTypeStandard   CampaignType = store.Standard
	CampaignTypeAutoEnroll CampaignType = store.AutoEnroll
)

func (CampaignType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "CampaignType", "The type of a campaign. It cannot change after the campaign is created. "+
		"With standard, the campaign calls the contacts that it got before launch, and completes after the last contact. "+
		"With auto_enroll, the campaign also accepts contacts when it is scheduled, running or paused, and runs until you stop it.",
		string(CampaignTypeStandard), string(CampaignTypeAutoEnroll))
}

// CampaignState is where a campaign is in its life.
type CampaignState string

const (
	CampaignStateDraft     CampaignState = store.Draft
	CampaignStateScheduled CampaignState = store.Scheduled
	CampaignStateRunning   CampaignState = store.Running
	CampaignStatePaused    CampaignState = store.Paused
	CampaignStateStopped   CampaignState = store.Stopped
	CampaignStateCompleted CampaignState = store.Completed
)

func (CampaignState) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "CampaignState", "The state of a campaign. "+
		"With draft, the campaign is not launched. With scheduled, the campaign waits for start_at. "+
		"With running, the campaign calls contacts. With paused, the campaign starts no new calls. "+
		"With stopped, the campaign was stopped and cannot start again. "+
		"With completed, the campaign has no more contacts to call.",
		string(CampaignStateDraft), string(CampaignStateScheduled), string(CampaignStateRunning),
		string(CampaignStatePaused), string(CampaignStateStopped), string(CampaignStateCompleted))
}

// CampaignSequence is what a campaign does with each contact.
type CampaignSequence struct {
	Steps      []CampaignStep `json:"steps" nullable:"false" doc:"The steps of the sequence. The list must have exactly one step."`
	DoubleDial bool           `json:"double_dial" doc:"If true, the router calls again immediately when nobody answers the first call of an attempt."`
}

// CampaignStep is the calls one step makes, and where each outcome leads.
type CampaignStep struct {
	Id         string             `json:"id" doc:"The ID of the step. It must be \"step_1\"."`
	ConfigId   string             `json:"config_id" doc:"The ID of the agent config for the calls of the step. It is the same as the config_id of the campaign."`
	Goal       string             `json:"goal" required:"false" maxLength:"2000" doc:"The goal of the conversation. The agent gets it on each call of the step. The router replaces each {{variable}} placeholder with the value of the contact. It must not be empty when you launch the campaign."`
	Attempts   []CampaignAttempt  `json:"attempts" nullable:"false" doc:"The attempts to call a contact. The list must have 1 to 10 items."`
	Outcomes   []CampaignOutcome  `json:"outcomes" nullable:"false" doc:"The possible outcomes of an answered call. The outcome do_not_call is always available. The IDs do_not_call, other and no_response are reserved."`
	Other      CampaignRoute      `json:"other" doc:"The route for an answered call that matches no outcome."`
	NoResponse CampaignRoute      `json:"no_response" doc:"The route for a contact when no attempt gets an answer. Its next.end must be \"unsuccessful\"."`
	Voicemail  *CampaignVoicemail `json:"voicemail,omitempty" required:"false" doc:"What the agent does when an answering machine answers. If it is absent, the action is off. To leave a message, the agent config must not use a speech-to-speech model."`
}

// CampaignVoicemail is what a step's call does on an answering machine.
type CampaignVoicemail struct {
	Action  CampaignVoicemailAction `json:"action"`
	Message string                  `json:"message,omitempty" maxLength:"1000" doc:"The message that the agent says word for word after the greeting of the answering machine. Then the call ends. The router replaces each {{variable}} placeholder with the value of the contact. With leave_message, it must not be empty or only spaces when you launch the campaign."`
}

// CampaignAttempt is one try at reaching a contact.
type CampaignAttempt struct {
	DelayMinutes int `json:"delay_minutes" doc:"The time from the start of the previous attempt, in minutes. If this time is outside the calling hours, the attempt moves to the next calling hours. For the first attempt, it must be 0. For other attempts, it must be 1 or higher and 43200 (30 days) or lower."`
}

// CampaignOutcome is one way an answered call can end.
type CampaignOutcome struct {
	Id          string       `json:"id" doc:"The ID of the outcome. It must start with a lowercase letter and have only lowercase letters, digits and underscores. It must have 64 characters or fewer. The IDs must be unique."`
	Name        string       `json:"name" doc:"The name of the outcome. It must not be empty when you launch the campaign."`
	Description string       `json:"description" doc:"The meaning of the outcome. A model reads the transcript and uses this description to select the outcome. It must not be empty when you launch the campaign."`
	Next        CampaignNext `json:"next"`
}

// CampaignRoute is where an answer leads.
type CampaignRoute struct {
	Next CampaignNext `json:"next"`
}

// CampaignNext ends the sequence for a contact.
type CampaignNext struct {
	End  *string `json:"end,omitempty" enum:"successful,unsuccessful" doc:"The end for the contact. With successful, the contact counts as converted."`
	Step *string `json:"step,omitempty" doc:"Reserved. It must be empty."`
}

// CallingHours is when a campaign may start a call, in the contact's local time.
type CallingHours struct {
	Windows       map[string][]CallingWindow `json:"windows" doc:"The call windows for each day. The keys are \"monday\" to \"sunday\". The campaign makes no calls on a day that is not in the map. The windows of a day must not overlap. The calling hours must have at least one window."`
	TimeZone      CampaignTimeZone           `json:"time_zone"`
	ExcludedDates []string                   `json:"excluded_dates" nullable:"false" doc:"The dates with no calls, in the format YYYY-MM-DD. Each date is a local date in the time zone of the calling hours."`
}

// CallingWindow is one stretch of a day.
type CallingWindow struct {
	Start string `json:"start" doc:"The start time, in the format HH:MM. The minutes must be a multiple of 15."`
	End   string `json:"end" doc:"The end time, in the format HH:MM. It must be after start and 24:00 or earlier. The minutes must be a multiple of 15."`
}

// CampaignTimeZone is the zone the calling hours are read in.
type CampaignTimeZone struct {
	Mode     string  `json:"mode" enum:"contact,fixed" doc:"How the router selects the time zone of the calling hours. With contact, the router uses the time_zone of the contact, then the time zone of the phone number, then fallback. With fixed, the router uses fixed."`
	Fallback string  `json:"fallback" doc:"The IANA time zone for the mode contact. With the mode contact, it must not be empty."`
	Fixed    *string `json:"fixed,omitempty" doc:"The IANA time zone for the mode fixed. With the mode fixed, it must not be empty."`
}

// ContactCounts is a campaign's contacts by stage. A call awaiting its outcome is in progress.
type ContactCounts struct {
	Total      int `json:"total"`
	Enrolled   int `json:"enrolled"`
	InProgress int `json:"in_progress"`
	Completed  int `json:"completed"`
	Rejected   int `json:"rejected"`
	Stopped    int `json:"stopped"`
	Failed     int `json:"failed"`
	Dialed     int `json:"dialed" doc:"The number of contacts that got one call or more."`
	Converted  int `json:"converted" doc:"The number of contacts with a successful end."`
}

// CampaignRequest is the settings of a campaign. A create needs a name; a change sets only
// what it sends.
type CampaignRequest struct {
	Name           *string            `json:"name,omitempty" minLength:"1" doc:"The name of the campaign. It is required when you create a campaign. It must not be only spaces."`
	Type           *CampaignType      `json:"type,omitempty" doc:"The type of the campaign. Defaults to standard. In an update, it must be the same as the current type."`
	ConfigId       *string            `json:"config_id,omitempty" doc:"The ID of the agent config for the calls. It also sets the config_id of the step in sequence."`
	FromNumber     *string            `json:"from_number,omitempty" doc:"The phone number that the campaign calls from. It must be one of the phone numbers of the app. If the campaign is not a draft, it cannot be empty."`
	DefaultCountry *string            `json:"default_country,omitempty" doc:"The ISO 3166-1 alpha-2 code of the country for contact numbers without a country code. If it is empty, the router uses \"US\"."`
	Concurrency    *int               `json:"concurrency,omitempty" minimum:"1" maximum:"50" doc:"The maximum number of calls of the campaign at the same time. Defaults to 1."`
	Sequence       *CampaignSequence  `json:"sequence,omitempty" doc:"What the campaign does with each contact. By default, the sequence has 4 attempts in 20 days and double_dial is true. If you set config_id and sequence, they must have the same config_id."`
	CallingHours   *CallingHours      `json:"calling_hours,omitempty" doc:"The times when the campaign can start calls. By default, the campaign calls on weekdays from 09:00 to 18:00 in the time zone of the contact."`
	Tags           *map[string]string `json:"tags,omitempty"`
}

func (*CampaignRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["concurrency"].Format = ""
	return schema
}

// Resolve checks a non-blank name when sent, calling_hours and tags.
func (r *CampaignRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	var name, hours *huma.ErrorDetail
	if r.Name != nil {
		name = blankProblem(prefix, "name", *r.Name, "must not be empty")
	}
	if _, err := parseCallingHours(r.CallingHours); err != nil {
		hours = invalid(prefix, "calling_hours", err.Error(), nil)
	}
	return problems(name, hours, tagsProblem(prefix, r.Tags))
}

// CampaignPage is one page of a customer's campaigns.
type CampaignPage struct {
	Items      []Campaign `json:"items" nullable:"false"`
	HasMore    bool       `json:"has_more"`
	NextCursor *string    `json:"next_cursor,omitempty" doc:"The value to set as cursor for the next page. It is absent on the last page."`
}
