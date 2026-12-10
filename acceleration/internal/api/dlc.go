package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"time"

	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/danielgtaylor/huma/v2"
)

// errNoDLC is what the 10DLC paths say on a deployment with nowhere to keep a registration.
var errNoDLC = notConfigured("dlc", "this deployment does not register 10DLC use cases")

var errNoBusinessProfile = notFound("this app has no business profile")

// maxReportBytes caps a registrar's report, which is a few hundred bytes of JSON.
const maxReportBytes = 64 << 10

// dlcError answers a 10DLC failure with the status it deserves. id is the use case or the
// opt-out in the path, "" for an operation with none.
func dlcError(err error, id string) error {
	switch {
	case errors.Is(err, dlc.ErrInvalid):
		return invalidRequest(err.Error()).WithExceptionFields(dlc.InvalidFields(err))
	case errors.Is(err, dlc.ErrLocked):
		return conflict(err.Error())
	case errors.Is(err, store.ErrUseCaseMoved):
		return conflict(fmt.Sprintf("the status of the use case with ID %q changed during the request: try again", quote.Value(id)))
	case errors.Is(err, store.ErrUnknownUseCase):
		return useCaseNotFound(id)
	case errors.Is(err, store.ErrUnknownOptOut):
		return notFound(fmt.Sprintf("the opt-out with ID %q does not exist or is revoked", quote.Value(id)))
	case errors.Is(err, store.ErrNoBusinessProfile):
		return errNoBusinessProfile
	}
	return stack.Wrap(err)
}

func useCaseNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the use case with ID %q does not exist", quote.Value(id)))
}

// dlcCustomer is the customer a 10DLC operation acts for, or the error to answer with.
func (s *Server) dlcCustomer(ctx context.Context) (string, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return "", errMissingCustomer
	}
	if s.dlc == nil {
		return "", errNoDLC
	}
	return customerID, nil
}

func (s *Server) getBusinessProfile(ctx context.Context, _ *struct{}) (*businessProfileResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := s.store.BusinessProfiles.Get(ctx, customerID)
	if err != nil {
		return nil, dlcError(err, "")
	}
	return &businessProfileResponse{Body: renderedProfile(profile)}, nil
}

func (s *Server) saveBusinessProfile(ctx context.Context, request *saveBusinessProfileRequest) (*businessProfileResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	profile := toStoreBusinessProfile(customerID, request.Body)
	if err := s.store.BusinessProfiles.Upsert(ctx, &profile); err != nil {
		return nil, err
	}
	return &businessProfileResponse{Body: renderedProfile(profile)}, nil
}

func (s *Server) listUseCases(ctx context.Context, request *listUseCasesRequest) (*useCasePageResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	after, err := decodeCursor[store.CreatedPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.UseCases.Select(ctx, customerID, request.Limit, after)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.DLCLimit(request.Limit))
	rendered := UseCasePage{HasMore: more, Items: make([]UseCase, 0, len(kept))}
	for _, useCase := range kept {
		item, err := s.renderedUseCase(ctx, useCase)
		if err != nil {
			return nil, err
		}
		rendered.Items = append(rendered.Items, item)
	}
	if more {
		last := kept[len(kept)-1]
		rendered.NextCursor = encodeCursor(store.CreatedPosition{At: last.CreatedAt, ID: last.ID})
	}
	return &useCasePageResponse{Body: rendered}, nil
}

func (s *Server) createUseCase(ctx context.Context, request *createUseCaseRequest) (*useCaseResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	useCase := store.UseCase{CustomerID: customerID}
	writeUseCase(&useCase, request.Body)
	if err := s.dlc.Create(ctx, &useCase, request.Body.Numbers); err != nil {
		return nil, dlcError(err, "")
	}
	return s.useCaseResponse(ctx, useCase)
}

func (s *Server) getUseCase(ctx context.Context, request *useCaseIDRequest) (*useCaseResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	useCase, err := s.store.UseCases.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, dlcError(err, request.Id)
	}
	return s.useCaseResponse(ctx, useCase)
}

func (s *Server) updateUseCase(ctx context.Context, request *updateUseCaseRequest) (*useCaseResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	useCase, err := s.store.UseCases.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, dlcError(err, request.Id)
	}
	writeUseCase(&useCase, request.Body)
	if err := s.dlc.Update(ctx, &useCase, request.Body.Numbers); err != nil {
		return nil, dlcError(err, request.Id)
	}
	return s.useCaseResponse(ctx, useCase)
}

func (s *Server) deleteUseCase(ctx context.Context, request *useCaseIDRequest) (*struct{}, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.dlc.Delete(ctx, customerID, request.Id); err != nil {
		return nil, dlcError(err, request.Id)
	}
	return nil, nil
}

func (s *Server) submitUseCase(ctx context.Context, request *useCaseIDRequest) (*useCaseResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	useCase, err := s.dlc.Submit(ctx, customerID, request.Id)
	if err != nil {
		return nil, dlcError(err, request.Id)
	}
	return s.useCaseResponse(ctx, useCase)
}

func (s *Server) listUseCaseReviews(ctx context.Context, request *listUseCaseReviewsRequest) (*reviewPageResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.store.UseCases.Get(ctx, customerID, request.Id); err != nil {
		return nil, dlcError(err, request.Id)
	}
	after, err := decodeCursor[store.CreatedPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.ReviewLogs.Select(ctx, customerID, request.Id, request.Limit, after)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.DLCLimit(request.Limit))
	rendered := ReviewPage{HasMore: more, Items: make([]UseCaseReview, 0, len(kept))}
	for _, log := range kept {
		rendered.Items = append(rendered.Items, renderedReview(log))
	}
	if more {
		last := kept[len(kept)-1]
		rendered.NextCursor = encodeCursor(store.CreatedPosition{At: last.CreatedAt, ID: last.ID})
	}
	return &reviewPageResponse{Body: rendered}, nil
}

func (s *Server) listOptOuts(ctx context.Context, request *listOptOutsRequest) (*optOutPageResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	after, err := decodeCursor[store.CreatedPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	found, err := s.store.OptOuts.Select(ctx, customerID, request.Limit, after)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.DLCLimit(request.Limit))
	rendered := OptOutPage{HasMore: more, Items: make([]OptOut, 0, len(kept))}
	for _, optOut := range kept {
		rendered.Items = append(rendered.Items, renderedOptOut(optOut))
	}
	if more {
		last := kept[len(kept)-1]
		rendered.NextCursor = encodeCursor(store.CreatedPosition{At: last.CreatedAt, ID: last.ID})
	}
	return &optOutPageResponse{Body: rendered}, nil
}

func (s *Server) createOptOut(ctx context.Context, request *createOptOutRequest) (*optOutResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	optOut := store.OptOut{
		CustomerID: customerID,
		Recipient:  strings.TrimSpace(request.Body.Recipient),
		Channel:    string(request.Body.Channel),
		Source:     "api",
	}
	if err := optOutRecipient(optOut.Recipient, optOut.Channel); err != nil {
		return nil, err
	}
	if request.Body.Source != nil {
		optOut.Source = *request.Body.Source
	}
	if err := s.store.OptOuts.Insert(ctx, &optOut); err != nil {
		return nil, err
	}
	return &optOutResponse{Body: renderedOptOut(optOut)}, nil
}

// errOptOutRecipient is a recipient an opt-out would never match: one is matched against the
// recipient of a text or call as it is written, a number in E.164 or, on iMessage, the email
// address of a handle (the Linq bridge writes such a STOP).
var errOptOutRecipient = APIError{Type: ErrorTypeInvalidRequest, Code: codeValidationFailed,
	Message: "recipient must be a phone number in E.164 format, or an email address if channel is imessage or all"}

// optOutRecipient refuses a recipient channel could never be reached at.
func optOutRecipient(recipient, channel string) error {
	if store.IsE164(recipient) {
		return nil
	}
	if channel != dlc.IMessage && channel != store.OptOutAll {
		return errOptOutRecipient
	}
	address, err := mail.ParseAddress(recipient)
	if err != nil || address.Address != recipient {
		return errOptOutRecipient
	}
	return nil
}

func (s *Server) revokeOptOut(ctx context.Context, request *revokeOptOutRequest) (*struct{}, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.store.OptOuts.Revoke(ctx, customerID, request.Id); err != nil {
		return nil, dlcError(err, request.Id)
	}
	return nil, nil
}

func (s *Server) getPhoneSandbox(ctx context.Context, _ *struct{}) (*phoneSandboxResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	usage, err := s.gate.Usage(ctx, customerID)
	if err != nil {
		return nil, err
	}
	return &phoneSandboxResponse{Body: PhoneSandbox{
		Enabled:            usage.Limits.Enabled,
		Sandboxed:          usage.Sandboxed,
		Recipients:         usage.Recipients,
		MaxRecipients:      usage.Limits.Recipients,
		MessagesToday:      usage.Messages,
		MessagesPerDay:     usage.Limits.MessagesPerDay,
		AudioSecondsToday:  usage.AudioSeconds,
		AudioMinutesPerDay: usage.Limits.AudioMinutesPerDay,
	}}, nil
}

func (s *Server) setSandboxRecipients(ctx context.Context, request *setSandboxRecipientsRequest) (*phoneSandboxResponse, error) {
	customerID, err := s.dlcCustomer(ctx)
	if err != nil {
		return nil, err
	}
	if s.gate == nil {
		return nil, invalidRequest("this deployment has no phone sandbox")
	}
	recipients := make([]string, 0, len(request.Body.Recipients))
	for _, recipient := range request.Body.Recipients {
		recipients = append(recipients, strings.TrimSpace(recipient))
	}
	if err := s.gate.SetRecipients(ctx, customerID, recipients); err != nil {
		return nil, dlcError(err, "")
	}
	return s.getPhoneSandbox(ctx, nil)
}

func (s *Server) listUseCasesForReview(ctx context.Context, request *listUseCasesForReviewRequest) (*reviewQueueResponse, error) {
	if s.dlc == nil {
		return nil, errNoDLC
	}
	after, err := decodeCursor[store.CreatedPosition](&request.Cursor)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	status := dlc.Submitted
	if request.Status != "" {
		status = string(request.Status)
	}
	found, err := s.store.UseCases.SelectInStatus(ctx, status, request.Limit, after)
	if err != nil {
		return nil, err
	}
	kept, more := page(found, store.DLCLimit(request.Limit))
	rendered := ReviewQueue{HasMore: more, Items: make([]UseCaseForReview, 0, len(kept))}
	for _, useCase := range kept {
		item, err := s.useCaseForReview(ctx, useCase, false)
		if err != nil {
			return nil, err
		}
		rendered.Items = append(rendered.Items, item)
	}
	if more {
		last := kept[len(kept)-1]
		rendered.NextCursor = encodeCursor(store.CreatedPosition{At: last.UpdatedAt, ID: last.ID})
	}
	return &reviewQueueResponse{Body: rendered}, nil
}

func (s *Server) getUseCaseForReview(ctx context.Context, request *useCaseIDRequest) (*useCaseForReviewResponse, error) {
	if s.dlc == nil {
		return nil, errNoDLC
	}
	useCase, err := s.store.UseCases.GetByID(ctx, request.Id)
	if err != nil {
		return nil, dlcError(err, request.Id)
	}
	rendered, err := s.useCaseForReview(ctx, useCase, true)
	if err != nil {
		return nil, err
	}
	return &useCaseForReviewResponse{Body: rendered}, nil
}

func (s *Server) reviewUseCase(ctx context.Context, request *reviewUseCaseRequest) (*useCaseForReviewResponse, error) {
	if s.dlc == nil {
		return nil, errNoDLC
	}
	body := request.Body
	useCase, err := s.dlc.Review(ctx, request.Id, string(body.Decision), body.Notes, body.Reviewer)
	if err != nil {
		return nil, dlcError(err, request.Id)
	}
	rendered, err := s.useCaseForReview(ctx, useCase, true)
	if err != nil {
		return nil, err
	}
	return &useCaseForReviewResponse{Body: rendered}, nil
}

// receiveDLCReport is the unauthenticated hook a registrar reports on brands and campaigns
// to. Each report is checked against the registrar's signing key, and then only says which
// use case to ask the registrar about.
func (s *Server) receiveDLCReport(w http.ResponseWriter, r *http.Request) {
	if s.dlc == nil {
		writeError(w, errNoDLC)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxReportBytes+1))
	if err != nil {
		writeError(w, invalidRequest("the router could not read the report"))
		return
	}
	if len(body) > maxReportBytes {
		writeError(w, payloadTooLarge("the report must be 64 KiB or smaller"))
		return
	}
	if err := s.dlc.Hook(r.Context(), r.Header, body); errors.Is(err, dlc.ErrRefused) {
		// The reason can name the deployment's settings, which are the operator's to read.
		s.logger.Warn("refused a 10DLC report", "error", store.SafeLogText(err.Error()))
		writeError(w, unauthenticated("the router cannot verify that the report is from the registrar"))
		return
	} else if err != nil {
		writeFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) useCaseResponse(ctx context.Context, useCase store.UseCase) (*useCaseResponse, error) {
	rendered, err := s.renderedUseCase(ctx, useCase)
	if err != nil {
		return nil, err
	}
	return &useCaseResponse{Body: rendered}, nil
}

func (s *Server) renderedUseCase(ctx context.Context, useCase store.UseCase) (UseCase, error) {
	numbers, err := s.store.UseCases.AssignedNumbers(ctx, useCase.CustomerID, useCase.ID)
	if err != nil {
		return UseCase{}, err
	}
	rendered := UseCase{
		Id: useCase.ID,
		UseCaseRequest: UseCaseRequest{
			Name:           useCase.Name,
			IsDefault:      useCase.IsDefault,
			UseCaseType:    useCase.UseCaseType,
			Description:    useCase.Description,
			MessageFlow:    useCase.MessageFlow,
			MessageSamples: useCase.MessageSamples,
			HelpMessage:    useCase.HelpMessage,
			OptOutMessage:  useCase.OptOutMessage,
			OptInMessage:   useCase.OptInMessage,
			EmbeddedLinks:  useCase.EmbeddedLinks,
			EmbeddedPhone:  useCase.EmbeddedPhone,
			AgeGated:       useCase.AgeGated,
			DirectLending:  useCase.DirectLending,
			Channels:       &useCase.Channels,
			Numbers:        numbers,
		},
		Status:           UseCaseStatus(useCase.Status),
		Vendor:           optional(useCase.Vendor),
		VendorCampaignId: optional(useCase.VendorCampaignID),
		VendorStatus:     optional(useCase.VendorStatus),
		CreatedAt:        useCase.CreatedAt,
		UpdatedAt:        useCase.UpdatedAt,
		SubmittedAt:      useCase.SubmittedAt,
		ApprovedAt:       useCase.ApprovedAt,
	}
	return rendered, nil
}

// useCaseForReview is a use case with what a reviewer reads it against: whose it is, the
// profile it was submitted on and, when asked, what happened to it so far.
func (s *Server) useCaseForReview(ctx context.Context, useCase store.UseCase, withReviews bool) (UseCaseForReview, error) {
	rendered, err := s.renderedUseCase(ctx, useCase)
	if err != nil {
		return UseCaseForReview{}, err
	}
	forReview := UseCaseForReview{UseCase: rendered, CustomerId: useCase.CustomerID}
	profile, err := s.store.BusinessProfiles.Get(ctx, useCase.CustomerID)
	if err == nil {
		shown := renderedProfile(profile)
		forReview.BusinessProfile = &shown
	} else if !errors.Is(err, store.ErrNoBusinessProfile) {
		return UseCaseForReview{}, err
	}
	if !withReviews {
		return forReview, nil
	}
	logs, err := s.store.ReviewLogs.Select(ctx, useCase.CustomerID, useCase.ID, store.DLCLimit(maxReviewsShown), nil)
	if err != nil {
		return UseCaseForReview{}, err
	}
	forReview.Reviews = make([]UseCaseReview, 0, len(logs))
	for _, log := range logs[:min(len(logs), maxReviewsShown)] {
		forReview.Reviews = append(forReview.Reviews, renderedReview(log))
	}
	return forReview, nil
}

// maxReviewsShown is as much of a use case's history as a reviewer is shown with it.
const maxReviewsShown = 200

func writeUseCase(useCase *store.UseCase, body UseCaseRequest) {
	useCase.Name = strings.TrimSpace(body.Name)
	useCase.IsDefault = body.IsDefault
	useCase.UseCaseType = body.UseCaseType
	useCase.Description = body.Description
	useCase.MessageFlow = body.MessageFlow
	useCase.MessageSamples = body.MessageSamples
	useCase.HelpMessage = body.HelpMessage
	useCase.OptOutMessage = body.OptOutMessage
	useCase.OptInMessage = body.OptInMessage
	useCase.EmbeddedLinks = body.EmbeddedLinks
	useCase.EmbeddedPhone = body.EmbeddedPhone
	useCase.AgeGated = body.AgeGated
	useCase.DirectLending = body.DirectLending
	useCase.Channels = store.UseCaseChannels{}
	if body.Channels != nil {
		useCase.Channels = *body.Channels
	}
}

func toStoreBusinessProfile(customerID string, body BusinessProfileRequest) store.BusinessProfile {
	profile := store.BusinessProfile{
		CustomerID:            customerID,
		LegalBusinessName:     body.LegalBusinessName,
		BrandName:             body.BrandName,
		LegalEntityType:       body.LegalEntityType,
		OrganizationType:      body.OrganizationType,
		RegistrationCountry:   body.BusinessRegistrationCountry,
		TaxID:                 body.TaxId,
		TaxIDCountry:          body.TaxIdIssuingCountry,
		WebsiteURL:            body.WebsiteUrl,
		Industry:              body.Industry,
		ContactFirstName:      body.AuthorizedContactFirstName,
		ContactLastName:       body.AuthorizedContactLastName,
		ContactTitle:          body.AuthorizedContactTitle,
		ContactEmail:          body.AuthorizedContactEmail,
		ContactPhone:          body.AuthorizedContactPhone,
		PrivacyPolicyURL:      body.PrivacyPolicyUrl,
		TermsURL:              body.TermsAndConditionsUrl,
		StockSymbol:           body.StockSymbol,
		StockExchange:         body.StockExchange,
		VerificationDocuments: body.BusinessVerificationDocuments,
	}
	if body.RegisteredAddress != nil {
		profile.Address = *body.RegisteredAddress
	}
	return profile
}

func renderedProfile(profile store.BusinessProfile) BusinessProfile {
	return BusinessProfile{
		BusinessProfileRequest: BusinessProfileRequest{
			LegalBusinessName:             profile.LegalBusinessName,
			BrandName:                     profile.BrandName,
			LegalEntityType:               profile.LegalEntityType,
			OrganizationType:              profile.OrganizationType,
			BusinessRegistrationCountry:   profile.RegistrationCountry,
			TaxId:                         profile.TaxID,
			TaxIdIssuingCountry:           profile.TaxIDCountry,
			RegisteredAddress:             &profile.Address,
			WebsiteUrl:                    profile.WebsiteURL,
			Industry:                      profile.Industry,
			AuthorizedContactFirstName:    profile.ContactFirstName,
			AuthorizedContactLastName:     profile.ContactLastName,
			AuthorizedContactTitle:        profile.ContactTitle,
			AuthorizedContactEmail:        profile.ContactEmail,
			AuthorizedContactPhone:        profile.ContactPhone,
			PrivacyPolicyUrl:              profile.PrivacyPolicyURL,
			TermsAndConditionsUrl:         profile.TermsURL,
			StockSymbol:                   profile.StockSymbol,
			StockExchange:                 profile.StockExchange,
			BusinessVerificationDocuments: profile.VerificationDocuments,
		},
		BrandId:     optional(profile.VendorBrandID),
		BrandStatus: optional(profile.BrandStatus),
		CreatedAt:   profile.CreatedAt,
		UpdatedAt:   profile.UpdatedAt,
	}
}

func renderedReview(log store.ReviewLog) UseCaseReview {
	review := UseCaseReview{
		Id:          log.ID,
		Actor:       ReviewActor(log.Actor),
		ActorName:   optional(log.ActorName),
		FromStatus:  UseCaseStatus(log.FromStatus),
		ToStatus:    UseCaseStatus(log.ToStatus),
		Notes:       optional(log.Notes),
		CreatedAt:   log.CreatedAt,
		SubmittedAt: log.SubmittedAt,
		ApprovedAt:  log.ApprovedAt,
	}
	if len(log.VendorPayload) > 0 {
		var payload map[string]any
		if json.Unmarshal(log.VendorPayload, &payload) == nil {
			review.VendorPayload = payload
		}
	}
	return review
}

func renderedOptOut(optOut store.OptOut) OptOut {
	return OptOut{
		Id:        optOut.ID,
		Recipient: optOut.Recipient,
		Channel:   OptOutChannel(optOut.Channel),
		Source:    optOut.Source,
		CreatedAt: optOut.CreatedAt,
	}
}

// BusinessProfileRequest is who an app is, as it tells it.
type BusinessProfileRequest struct {
	LegalBusinessName             string               `json:"legal_business_name,omitempty" maxLength:"255" doc:"The registered legal name of the business."`
	BrandName                     string               `json:"brand_name,omitempty" maxLength:"255" doc:"The name that people know the business by. If it is empty, the router registers the brand with legal_business_name."`
	LegalEntityType               string               `json:"legal_entity_type,omitempty" enum:"corporation,llc,partnership,sole_proprietor,other"`
	OrganizationType              string               `json:"organization_type,omitempty" enum:"private,public,nonprofit,government"`
	BusinessRegistrationCountry   string               `json:"business_registration_country,omitempty" maxLength:"2" doc:"The country where the business is registered, as an ISO 3166-1 alpha-2 code."`
	TaxId                         string               `json:"tax_id,omitempty" maxLength:"64" doc:"The tax ID of the business, for example the EIN in the US. If legal_entity_type is not \"sole_proprietor\", you must set it before you submit a use case."`
	TaxIdIssuingCountry           string               `json:"tax_id_issuing_country,omitempty" maxLength:"2" doc:"The country that issued tax_id, as an ISO 3166-1 alpha-2 code. If it is empty, the router uses business_registration_country."`
	RegisteredAddress             *store.PostalAddress `json:"registered_address,omitempty"`
	WebsiteUrl                    string               `json:"website_url,omitempty" maxLength:"2048"`
	Industry                      string               `json:"industry,omitempty" maxLength:"64" doc:"The vertical of the business in the campaign registry, for example technology, healthcare or retail."`
	AuthorizedContactFirstName    string               `json:"authorized_contact_first_name,omitempty" maxLength:"100"`
	AuthorizedContactLastName     string               `json:"authorized_contact_last_name,omitempty" maxLength:"100"`
	AuthorizedContactTitle        string               `json:"authorized_contact_title,omitempty" maxLength:"100"`
	AuthorizedContactEmail        string               `json:"authorized_contact_email,omitempty" maxLength:"255"`
	AuthorizedContactPhone        string               `json:"authorized_contact_phone,omitempty" maxLength:"20" doc:"The phone number of the authorized contact, in E.164 format."`
	PrivacyPolicyUrl              string               `json:"privacy_policy_url,omitempty" maxLength:"2048"`
	TermsAndConditionsUrl         string               `json:"terms_and_conditions_url,omitempty" maxLength:"2048"`
	StockSymbol                   string               `json:"stock_symbol,omitempty" maxLength:"10" doc:"The stock symbol of a public company. You must set it before you submit a use case if organization_type is \"public\"."`
	StockExchange                 string               `json:"stock_exchange,omitempty" maxLength:"20" doc:"The stock exchange of a public company, for example NASDAQ or NYSE."`
	BusinessVerificationDocuments []string             `json:"business_verification_documents,omitempty" maxItems:"10" doc:"URLs of documents that a reviewer can ask for, for example the articles of incorporation."`
}

func (*BusinessProfileRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The business profile of an app, for 10DLC registration. You can save it with empty fields. " +
		"When you submit a use case, the response is a 400 that lists the missing fields."
	return schema
}

// BusinessProfile is an app's profile as it was saved.
type BusinessProfile struct {
	BusinessProfileRequest
	BrandId     *string   `json:"brand_id,omitempty" doc:"The ID of the brand at the vendor. It is absent until the router registers the brand."`
	BrandStatus *string   `json:"brand_status,omitempty" doc:"The status of the brand at the vendor, for example VERIFIED."`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (*BusinessProfile) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The business profile of an app, with the brand at the vendor."
	return schema
}

type saveBusinessProfileRequest struct {
	Body BusinessProfileRequest
}

type businessProfileResponse struct {
	Body BusinessProfile
}

// UseCaseStatus is where a use case stands.
type UseCaseStatus string

func (UseCaseStatus) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "UseCaseStatus",
		"The status of a use case. With draft, changes_requested or vendor_rejected, you can edit and "+
			"submit the use case. With submitted, the use case waits for the review of Stream. With "+
			"vendor_pending, the use case waits for the vendor. With approved, the registration is "+
			"complete. With rejected, you cannot edit or submit the use case.",
		dlc.Statuses...)
}

// ReviewActor is who moved a use case.
type ReviewActor string

func (ReviewActor) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ReviewActor", "Who changed the status of a use case. With app, the app "+
		"changed it. With staff, Stream staff changed it. With vendor, the vendor changed it.",
		dlc.ActorApp, dlc.ActorStaff, dlc.ActorVendor)
}

// UseCaseRequest is what an app writes on a use case.
type UseCaseRequest struct {
	Name           string                 `json:"name" minLength:"1" maxLength:"120"`
	IsDefault      bool                   `json:"is_default,omitempty" doc:"If true, the router uses this use case for each number that has no other use case. The first use case of an app becomes its default."`
	UseCaseType    string                 `json:"use_case_type,omitempty" maxLength:"64" doc:"The use case type in the campaign registry, for example CUSTOMER_CARE, ACCOUNT_NOTIFICATION, 2FA, MARKETING or MIXED."`
	Description    string                 `json:"description,omitempty" maxLength:"4096" doc:"The purpose of the messages. To submit the use case, it must have 40 or more characters."`
	MessageFlow    string                 `json:"message_flow,omitempty" maxLength:"4096" doc:"How a recipient opts in, and where a reviewer can see it. To submit the use case, it must have 40 or more characters."`
	MessageSamples []string               `json:"message_samples,omitempty" maxItems:"5" doc:"Samples of the messages that the app sends. To submit the use case, the list must have 2 or more items, each with 20 or more characters."`
	HelpMessage    string                 `json:"help_message,omitempty" maxLength:"320" doc:"The reply to HELP: who you are and how to get support."`
	OptOutMessage  string                 `json:"opt_out_message,omitempty" maxLength:"320" doc:"The reply to STOP."`
	OptInMessage   string                 `json:"opt_in_message,omitempty" maxLength:"320" doc:"The reply to START. If it is empty, the router sends a default reply."`
	EmbeddedLinks  bool                   `json:"embedded_links,omitempty"`
	EmbeddedPhone  bool                   `json:"embedded_phone,omitempty"`
	AgeGated       bool                   `json:"age_gated,omitempty"`
	DirectLending  bool                   `json:"direct_lending,omitempty"`
	Channels       *store.UseCaseChannels `json:"channels,omitempty" doc:"The data that RCS, WhatsApp, iMessage and voice registration need. Stream reviews it with the use case."`
	Numbers        []string               `json:"numbers,omitempty" maxItems:"500" doc:"The phone numbers of the app that are assigned to this use case, in E.164 format. With an empty list, the use case has no assigned numbers. If you do not set it in an update, the stored value does not change."`
}

func (*UseCaseRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A 10DLC use case. It states the purpose of the texts and calls of an app."
	return schema
}

// UseCase is a use case and where it stands.
type UseCase struct {
	Id string `json:"id"`
	UseCaseRequest
	Status           UseCaseStatus `json:"status"`
	Vendor           *string       `json:"vendor,omitempty" doc:"The vendor that registers the campaign. It is absent before Stream approves the use case."`
	VendorCampaignId *string       `json:"vendor_campaign_id,omitempty"`
	VendorStatus     *string       `json:"vendor_status,omitempty" doc:"The status of the campaign at the vendor, for example TCR_ACCEPTED."`
	CreatedAt        time.Time     `json:"created_at"`
	UpdatedAt        time.Time     `json:"updated_at"`
	SubmittedAt      *time.Time    `json:"submitted_at,omitempty"`
	ApprovedAt       *time.Time    `json:"approved_at,omitempty"`
}

func (*UseCase) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A 10DLC use case of an app, with its status. Stream reviews the use case, " +
		"and then the vendor registers it as a campaign."
	return schema
}

// UseCasePage is one page of an app's use cases.
type UseCasePage struct {
	HasMore    bool      `json:"has_more"`
	Items      []UseCase `json:"items" nullable:"false"`
	NextCursor *string   "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it as `cursor`. It is absent on the last page.\""
}

// UseCaseReview is one move a use case made.
type UseCaseReview struct {
	Id            string         `json:"id"`
	Actor         ReviewActor    `json:"actor"`
	ActorName     *string        `json:"actor_name,omitempty" doc:"The name of the reviewer or of the vendor."`
	FromStatus    UseCaseStatus  `json:"from_status"`
	ToStatus      UseCaseStatus  `json:"to_status"`
	Notes         *string        `json:"notes,omitempty" doc:"The notes of the reviewer or of the vendor."`
	VendorPayload map[string]any `json:"vendor_payload,omitempty" doc:"The response of the vendor, unchanged."`
	CreatedAt     time.Time      `json:"created_at"`
	SubmittedAt   *time.Time     `json:"submitted_at,omitempty"`
	ApprovedAt    *time.Time     `json:"approved_at,omitempty"`
}

func (*UseCaseReview) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A change of the status of a use case. This record does not change."
	return schema
}

// ReviewPage is one page of a use case's history, oldest first.
type ReviewPage struct {
	HasMore    bool            `json:"has_more"`
	Items      []UseCaseReview `json:"items" nullable:"false"`
	NextCursor *string         "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it as `cursor`. It is absent on the last page.\""
}

// UseCaseForReview is a use case as Stream's reviewer reads it.
type UseCaseForReview struct {
	UseCase
	CustomerId      string           `json:"customer_id" doc:"The ID of the app of the use case."`
	BusinessProfile *BusinessProfile `json:"business_profile,omitempty"`
	Reviews         []UseCaseReview  `json:"reviews,omitempty" doc:"The status changes of the use case, oldest first. It has 200 items or fewer. A list of use cases does not include it."`
}

func (*UseCaseForReview) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A use case with the ID of its app and the current business profile of the app."
	return schema
}

// ReviewQueue is one page of use cases waiting on Stream.
type ReviewQueue struct {
	HasMore    bool               `json:"has_more"`
	Items      []UseCaseForReview `json:"items" nullable:"false"`
	NextCursor *string            "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it as `cursor`. It is absent on the last page.\""
}

// ReviewDecision is what Stream's reviewer decided.
type ReviewDecision string

func (ReviewDecision) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "ReviewDecision",
		"The decision of the reviewer. With approve, the router sends the use case to the vendor. If "+
			"this deployment has no vendor, the use case is approved. With request_changes, the app can "+
			"edit the use case and submit it again. With reject, the use case cannot be edited or submitted.",
		dlc.Approve, dlc.RequestChanges, dlc.Reject)
}

// ReviewUseCaseRequest is a reviewer's decision.
type ReviewUseCaseRequest struct {
	Decision ReviewDecision `json:"decision"`
	Notes    string         `json:"notes,omitempty" maxLength:"4096" doc:"The changes that the app must make, or the reason why the use case is rejected. If decision is not \"approve\", notes must not be empty."`
	Reviewer string         `json:"reviewer,omitempty" maxLength:"255" doc:"The name of the reviewer. The app sees it in the review history of the use case."`
}

// Resolve requires notes unless the use case is approved, since the app reads them to fix it.
func (r *ReviewUseCaseRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if r.Decision != dlc.Approve {
		return problems(blankProblem(prefix, "notes", r.Notes, "must not be empty if decision is not \"approve\""))
	}
	return nil
}

// OptOutChannel is what a recipient opted out of.
type OptOutChannel string

func (OptOutChannel) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "OptOutChannel", "The channel of an opt-out. With all, the opt-out applies to all channels.",
		dlc.OptOutChannels...)
}

// OptOut is somebody who asked not to be reached.
type OptOut struct {
	Id        string        `json:"id"`
	Recipient string        `json:"recipient" doc:"The phone number in E.164 format, or the email address of an iMessage handle."`
	Channel   OptOutChannel `json:"channel"`
	Source    string        `json:"source" doc:"The source of the opt-out. With keyword, the recipient sent STOP. With campaign, the recipient asked during a campaign call to get no more calls. With api or dashboard, the app recorded it."`
	CreatedAt time.Time     `json:"created_at"`
}

func (*OptOut) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A recipient who asked to get no messages or calls. The router sends no message " +
		"and makes no call to the recipient on the channel until you revoke the opt-out or the recipient sends START."
	return schema
}

// OptOutPage is one page of an app's opt-outs, newest first.
type OptOutPage struct {
	HasMore    bool     `json:"has_more"`
	Items      []OptOut `json:"items" nullable:"false"`
	NextCursor *string  "json:\"next_cursor,omitempty\" doc:\"The cursor of the next page. Set it as `cursor`. It is absent on the last page.\""
}

// CreateOptOutRequest records an opt-out the app heard about another way.
type CreateOptOutRequest struct {
	Recipient string        `json:"recipient" minLength:"2" maxLength:"254" doc:"The phone number in E.164 format. If channel is \"imessage\" or \"all\", it can also be the email address of an iMessage handle."`
	Channel   OptOutChannel `json:"channel"`
	Source    *string       `json:"source,omitempty" enum:"api,dashboard" doc:"The source of the opt-out. Defaults to api."`
}

// PhoneSandbox is where an app stands against the sandbox today.
type PhoneSandbox struct {
	Enabled            bool     `json:"enabled" doc:"If true, the sandbox limits apply to an app with no approved use case."`
	Sandboxed          bool     `json:"sandboxed" doc:"If true, the sandbox limits apply to this app. They apply until a use case of the app is approved."`
	Recipients         []string `json:"recipients" nullable:"false" doc:"The only phone numbers that a sandboxed app can send messages to and call."`
	MaxRecipients      int      `json:"max_recipients"`
	MessagesToday      int64    `json:"messages_today" doc:"The number of messages that the app sent in the sandbox since 00:00 UTC."`
	MessagesPerDay     int64    `json:"messages_per_day"`
	AudioSecondsToday  int64    `json:"audio_seconds_today" doc:"The duration of the outbound calls of the app in the sandbox since 00:00 UTC, in seconds."`
	AudioMinutesPerDay int64    `json:"audio_minutes_per_day"`
}

func (*PhoneSandbox) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The sandbox of an app: the limits on messages and calls before a 10DLC use case of the app is approved, and the usage since 00:00 UTC."
	return schema
}

// SetSandboxRecipientsRequest replaces the numbers a sandboxed app may reach.
type SetSandboxRecipientsRequest struct {
	Recipients []string `json:"recipients" nullable:"false" maxItems:"10" doc:"Phone numbers in E.164 format. If max_recipients is higher than 0, the list must have max_recipients items or fewer."`
}

type listUseCasesRequest struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of use cases in a page. Defaults to 50."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
}

type useCasePageResponse struct {
	Body UseCasePage
}

type createUseCaseRequest struct {
	Body UseCaseRequest
}

type updateUseCaseRequest struct {
	Id   string `path:"id"`
	Body UseCaseRequest
}

type useCaseIDRequest struct {
	Id string `path:"id"`
}

type useCaseResponse struct {
	Body UseCase
}

type listUseCaseReviewsRequest struct {
	Id     string `path:"id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of status changes in a page. Defaults to 50."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
}

type reviewPageResponse struct {
	Body ReviewPage
}

type listOptOutsRequest struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of opt-outs in a page. Defaults to 50."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page. By default, the response is the first page."`
}

type optOutPageResponse struct {
	Body OptOutPage
}

type createOptOutRequest struct {
	Body CreateOptOutRequest
}

type optOutResponse struct {
	Body OptOut
}

type revokeOptOutRequest struct {
	Id string `path:"id"`
}

type phoneSandboxResponse struct {
	Body PhoneSandbox
}

type setSandboxRecipientsRequest struct {
	Body SetSandboxRecipientsRequest
}

type listUseCasesForReviewRequest struct {
	Status UseCaseStatus `query:"status" doc:"The status of the use cases. Defaults to submitted."`
	Limit  int           `query:"limit" minimum:"1" maximum:"200" doc:"The maximum number of use cases in a page. Defaults to 50."`
	Cursor string        `query:"cursor" doc:"The next_cursor of the previous page. The status must be the same as in the previous request. By default, the response is the first page."`
}

type reviewQueueResponse struct {
	Body ReviewQueue
}

type useCaseForReviewResponse struct {
	Body UseCaseForReview
}

type reviewUseCaseRequest struct {
	Id   string `path:"id"`
	Body ReviewUseCaseRequest
}

// registerDLC declares the 10DLC operations: an app's profile, use cases, opt-outs and
// sandbox, which are server-side only, and Stream staff's review, which takes the ops key.
func (s *Server) registerDLC(route *apirouting.Router) {
	customerErrors := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden}
	withNotFound := append(slices.Clone(customerErrors), http.StatusNotFound)
	withConflict := append(slices.Clone(withNotFound), http.StatusConflict)

	route.Get("/phone/business-profile", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getBusinessProfile",
		Summary:     "Get the business profile",
		Description: "Returns the business profile of the app, with the brand at the vendor. If the app has " +
			"no business profile, the response is a 404. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The profile"}},
		Errors:    withNotFound,
	}, s.getBusinessProfile))
	route.Put("/phone/business-profile", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "saveBusinessProfile",
		Summary:     "Save the business profile",
		Description: "Replaces the business profile of the app. When you submit a use case, the router " +
			"checks that the profile is complete. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The saved profile"}},
		Errors:    customerErrors,
	}, s.saveBusinessProfile))
	route.Get("/phone/use-cases", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUseCases",
		Summary:     "List 10DLC use cases",
		Description: "Lists the use cases of the app, newest first. A client device cannot call it.",
		Responses:   map[string]*huma.Response{"200": {Description: "A page of use cases"}},
		Errors:      customerErrors,
	}, s.listUseCases))
	route.Post("/phone/use-cases", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createUseCase",
		Summary:     "Create a 10DLC use case",
		Description: "Creates a use case with the status draft. The router checks that the use case is " +
			"complete only when you submit it. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses:     map[string]*huma.Response{"201": {Description: "The draft use case"}},
		Errors:        customerErrors,
	}, s.createUseCase))
	route.Get("/phone/use-cases/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getUseCase",
		Summary:     "Get a 10DLC use case",
		Description: "Returns a use case of the app. A client device cannot call it.",
		Responses:   map[string]*huma.Response{"200": {Description: "The use case"}},
		Errors:      withNotFound,
	}, s.getUseCase))
	route.Put("/phone/use-cases/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateUseCase",
		Summary:     "Update a 10DLC use case",
		Description: "Replaces the fields of a use case. You can edit a use case only with the status draft, " +
			"changes_requested or vendor_rejected. Otherwise, the response is a 409. A field that you do not " +
			"set gets its default value, unless its description says otherwise. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The use case"}},
		Errors:    withConflict,
	}, s.updateUseCase))
	route.Delete("/phone/use-cases/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "deleteUseCase",
		Summary:       "Delete a 10DLC use case",
		Description:   "Deletes a use case. If the status is vendor_pending or approved, the response is a 409. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "The use case is deleted"}},
		Errors:        withConflict,
	}, s.deleteUseCase))
	route.Post("/phone/use-cases/{id}/submit", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "submitUseCase",
		Summary:     "Submit a 10DLC use case for review",
		Description: "Sends a use case to the review of Stream. The use case and the business profile must " +
			"have all the fields that the registry needs. Otherwise, the response is a 400 that lists the " +
			"missing fields. Its exception_fields has each missing field, as business_profile.<field> or " +
			"use_case.<field>. You can submit a use case only with the status draft, changes_requested or " +
			"vendor_rejected. Otherwise, the response is a 409. When Stream approves the use case, the router " +
			"registers it with the vendor. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The submitted use case"}},
		Errors:    withConflict,
	}, s.submitUseCase))
	route.Get("/phone/use-cases/{id}/reviews", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUseCaseReviews",
		Summary:     "List the review history of a use case",
		Description: "Lists the status changes of a use case, oldest first, with the actor of each change. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "A page of status changes"}},
		Errors:    withNotFound,
	}, s.listUseCaseReviews))
	route.Get("/phone/opt-outs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listOptOuts",
		Summary:     "List opt-outs",
		Description: "Lists the opt-outs of the app that are not revoked, newest first. A client device cannot call it.",
		Responses:   map[string]*huma.Response{"200": {Description: "A page of opt-outs"}},
		Errors:      customerErrors,
	}, s.listOptOuts))
	route.Post("/phone/opt-outs", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createOptOut",
		Summary:     "Record an opt-out",
		Description: "Records an opt-out. The router then sends no message and makes no call to the recipient " +
			"on the channel. With the channel all, this applies to all channels. When a recipient sends STOP, " +
			"the router records the opt-out. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses:     map[string]*huma.Response{"201": {Description: "The new opt-out, or the opt-out that already exists for the recipient and the channel"}},
		Errors:        customerErrors,
	}, s.createOptOut))
	route.Delete("/phone/opt-outs/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID:   "revokeOptOut",
		Summary:       "Revoke an opt-out",
		Description:   "Revokes an opt-out. The router stores the revoked opt-out. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "The opt-out is revoked"}},
		Errors:        withNotFound,
	}, s.revokeOptOut))
	route.Get("/phone/sandbox", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getPhoneSandbox",
		Summary:     "Get the sandbox",
		Description: "Returns the sandbox limits of the app and the usage since 00:00 UTC. The limits apply " +
			"before a use case of the app is approved. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The sandbox"}},
		Errors:    customerErrors,
	}, s.getPhoneSandbox))
	route.Put("/phone/sandbox/recipients", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setSandboxRecipients",
		Summary:     "Set the sandbox recipients",
		Description: "Replaces the phone numbers that a sandboxed app can send messages to and call. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The sandbox"}},
		Errors:    customerErrors,
	}, s.setSandboxRecipients))
}

func (s *Server) registerManageDLC(route *apirouting.Router) {
	staffErrors := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict}
	route.Get("/use-cases", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listUseCasesForReview",
		Summary:     "List use cases for review",
		Description: "Lists the use cases of all apps with one status, with the oldest update first. Each use " +
			"case has the business profile of its app. Only Stream staff can call it, with a management JWT " +
			"that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "A page of use cases"}},
		Errors:    staffErrors,
	}, s.listUseCasesForReview))
	route.Get("/use-cases/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getUseCaseForReview",
		Summary:     "Get a use case for review",
		Description: "Returns a use case with its app, the business profile and the review history. " +
			"Only Stream staff can call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The use case"}},
		Errors:    staffErrors,
	}, s.getUseCaseForReview))
	route.Post("/use-cases/{id}/review", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "reviewUseCase",
		Summary:     "Review a submitted use case",
		Description: "Approves or rejects a submitted use case, or returns it to the app for changes. If you " +
			"approve it, the router registers the brand and the campaign with the vendor, and the vendor then " +
			"approves or rejects the campaign. If this deployment has no vendor, the use case is approved. " +
			"If the use case does not have the status submitted, the response is a 409. Only Stream staff can " +
			"call it, with a management JWT that has the scope `manage`. A client device cannot call it.",
		Tags:      []string{staffTag},
		Security:  manageSecurity,
		Responses: map[string]*huma.Response{"200": {Description: "The reviewed use case"}},
		Errors:    staffErrors,
	}, s.reviewUseCase))
}
