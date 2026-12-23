package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/callapp"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/sipuri"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/danielgtaylor/huma/v2"
)

// The phone paths are served only when a deployment configured telephony. Without it they
// answer 400 with what is missing rather than 404, because the path exists and it is the
// deployment that is incomplete.

// listPhoneVendors reports every vendor and whether it can be used.
func (s *Server) listPhoneVendors(ctx context.Context, _ *listPhoneVendorsRequest) (*listPhoneVendorsResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return &listPhoneVendorsResponse{Body: []PhoneVendor{}}, nil
	}

	registry := s.phone.Registry()
	ready := map[string]struct{}{}
	for _, name := range registry.Available() {
		ready[name] = struct{}{}
	}

	vendors := make([]PhoneVendor, 0, len(registry.Vendors()))
	for _, vendor := range registry.Vendors() {
		_, usable := ready[vendor.Vendor]
		listed := PhoneVendor{
			Vendor:       vendor.Vendor,
			Implemented:  vendor.Implemented,
			Ready:        usable,
			Capabilities: phoneCapabilities(vendor.Capabilities),
		}
		if operations := phoneOperations(vendor.Operations); len(operations) > 0 {
			listed.Operations = &operations
		}
		if missing := vendor.Missing(); len(missing) > 0 {
			listed.MissingCredentials = &missing
		}
		vendors = append(vendors, listed)
	}
	return &listPhoneVendorsResponse{Body: vendors}, nil
}

// searchPhoneNumbers asks what is for sale, at one vendor or at every usable one.
func (s *Server) searchPhoneNumbers(ctx context.Context, request *searchPhoneNumbersRequest) (*searchPhoneNumbersResponse, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	// Voice is what an agent needs, so it is always required, on top of whatever else
	// was asked for.
	search := phone.Search{
		Country:      request.Country,
		Capabilities: []phone.Capability{phone.Voice},
	}
	if request.AreaCode.ptr() != nil {
		search.AreaCode = *request.AreaCode.ptr()
	}
	if request.Contains.ptr() != nil {
		search.Contains = *request.Contains.ptr()
	}
	if request.Prefix.ptr() != nil {
		search.Prefix = *request.Prefix.ptr()
	}
	if request.Locality.ptr() != nil {
		search.Locality = *request.Locality.ptr()
	}
	if request.AdministrativeArea.ptr() != nil {
		search.AdministrativeArea = *request.AdministrativeArea.ptr()
	}
	if request.NumberType.ptr() != nil {
		search.Type = phone.NumberType(*request.NumberType.ptr())
	}
	if request.Features.ptr() != nil {
		for _, feature := range *request.Features.ptr() {
			if capability := phone.Capability(feature); capability != phone.Voice {
				search.Capabilities = append(search.Capabilities, capability)
			}
		}
	}
	if request.Limit.ptr() != nil {
		search.Limit = *request.Limit.ptr()
	}

	offers, err := s.searchOffers(ctx, request.Vendor.ptr(), search)
	if errors.Is(err, phone.ErrNotImplemented) {
		return nil, notConfigured("telephony", fmt.Sprintf("this deployment cannot search numbers of the vendor %q",
			quote.Value(value(request.Vendor.ptr()))))
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}

	result := NumberSearchResult{
		Numbers: make([]AvailableNumber, 0, len(offers.Numbers)),
		Skipped: make([]SkippedVendor, 0, len(offers.Skipped)),
	}
	for _, number := range offers.Numbers {
		available := AvailableNumber{
			E164:         number.E164,
			Vendor:       number.Vendor,
			Country:      number.Country,
			Capabilities: phoneCapabilities(number.Capabilities),
		}
		if number.Region != "" {
			available.Region = &number.Region
		}
		if number.Locality != "" {
			available.Locality = &number.Locality
		}
		if number.Type != "" {
			kind := PhoneNumberType(number.Type)
			available.NumberType = &kind
		}
		if number.MonthlyCostMicros != 0 {
			cost := number.MonthlyCostMicros
			available.MonthlyCostMicros = &cost
		}
		result.Numbers = append(result.Numbers, available)
	}
	for _, skipped := range offers.Skipped {
		result.Skipped = append(result.Skipped, SkippedVendor{
			Vendor: skipped.Vendor,
			Reason: skipReason(s.logger, skipped),
		})
	}
	return &searchPhoneNumbersResponse{Body: result}, nil
}

// searchOffers asks one vendor when one is named and all of them when none is, so both
// answer in the same shape.
func (s *Server) searchOffers(
	ctx context.Context,
	vendor *string,
	search phone.Search,
) (phone.Offers, error) {
	if vendor == nil || *vendor == "" {
		return s.phone.SearchAll(ctx, search)
	}
	offered, err := s.phone.Search(ctx, *vendor, search)
	if err != nil {
		return phone.Offers{}, err
	}
	return phone.Offers{Numbers: offered}, nil
}

// listPhoneNumbers returns what the calling customer holds.
func (s *Server) listPhoneNumbers(ctx context.Context, request *listPhoneNumbersRequest) (*listPhoneNumbersResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	includeReleased := request.IncludeReleased.ptr() != nil && *request.IncludeReleased.ptr()
	held, err := s.phone.Numbers(ctx, customerID, includeReleased)
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}

	numbers := make([]PhoneNumber, 0, len(held))
	for _, number := range held {
		numbers = append(numbers, phoneNumber(number))
	}
	return &listPhoneNumbersResponse{Body: numbers}, nil
}

// buyPhoneNumber buys a number for the calling customer.
func (s *Server) buyPhoneNumber(ctx context.Context, request *buyPhoneNumberRequest) (*buyPhoneNumberResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	tags := phoneTags(request.Body.Tags)
	if err := tags.Validate(); err != nil {
		return nil, invalidRequest(err.Error())
	}

	purchase := phone.Purchase{
		Vendor: request.Body.Vendor,
		E164:   request.Body.E164,
		Owner:  routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Tags: tags},
	}
	if request.Body.Country != nil {
		purchase.Country = *request.Body.Country
	}

	bought, err := s.phone.Buy(ctx, purchase)
	if errors.Is(err, phone.ErrNotImplemented) {
		return nil, notConfigured("telephony", fmt.Sprintf("this deployment cannot buy numbers from the vendor %q",
			quote.Value(request.Body.Vendor)))
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}
	return &buyPhoneNumberResponse{Body: phoneNumber(bought)}, nil
}

// releasePhoneNumber gives a number back.
func (s *Server) releasePhoneNumber(ctx context.Context, request *releasePhoneNumberRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	err := s.phone.Release(ctx, customerID, request.E164)
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.E164)
	}
	if errors.Is(err, phone.ErrNumberSettling) {
		s.logger.Info("a phone vendor refused to release a number it is still setting up", "error", err)
		return nil, errNumberSettling
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}
	return nil, nil
}

// attachPhoneNumber points a number at a Stream call.
func (s *Server) attachPhoneNumber(ctx context.Context, request *attachPhoneNumberRequest) (*attachPhoneNumberResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	attachment := phone.Attachment{CustomerID: customerID, E164: request.E164}
	if request.Body != nil {
		if request.Body.AllowedIps != nil {
			attachment.AllowedIPs = *request.Body.AllowedIps
		}
	}

	attached, err := s.phone.Attach(ctx, attachment)
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.E164)
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, err
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}

	// Attaching never sets the agent, so it is read back for a worker to learn that its
	// number's calls will not be dispatched to it.
	held, err := s.store.PhoneNumbers.GetByE164(ctx, customerID, request.E164)
	if err != nil {
		return nil, err
	}
	body := AttachedNumber{TrunkId: attached.TrunkID,
		RouteId:       attached.RouteID,
		SipUri:        attached.Bridge.URI,
		AgentConfigId: phoneNumber(held).AgentConfigId}
	// The customer, not a vendor, points a number on their own trunk at the trunk, so only
	// they are given its credentials.
	if held.Vendor == phone.SIPTrunkVendor {
		if attached.Bridge.Username != "" {
			body.SipUsername = &attached.Bridge.Username
		}
		if attached.Bridge.Password != "" {
			body.SipPassword = &attached.Bridge.Password
		}
	}
	return &attachPhoneNumberResponse{Body: body}, nil
}

// setPhoneNumberAgent makes an agent config answer a number's calls instead of dispatch.
func (s *Server) setPhoneNumberAgent(ctx context.Context, request *setPhoneNumberAgentRequest) (*setPhoneNumberAgentResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	held, err := s.store.PhoneNumbers.GetByE164(ctx, customerID, request.E164)
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.E164)
	}
	if err != nil {
		return nil, err
	}
	if held.AttachedAt == nil {
		return nil, errNumberNotAttached
	}
	// Every caller of such a number lands in the one call, where a session per caller
	// cannot be started.
	if held.StreamCallID != "" {
		return nil, errNumberOnItsOwnCall
	}
	config, err := s.configFor(ctx, customerID, request.Body.ConfigId, request.Body.Agent)
	if err != nil {
		return nil, err
	}
	if config == nil {
		return nil, invalidRequest("the request has no config_id or agent: set one of them")
	}

	err = s.store.PhoneNumbers.SetAgent(ctx, customerID, request.E164, config.ID)
	if isNumberNotHeld(err) {
		return nil, errNumberNotAttached
	}
	if err != nil {
		// Deleted since configFor read it.
		return nil, unknownOr(err, store.ErrNoAgentConfig, errUnknownConfig)
	}
	held.ConfigID = config.ID
	return &setPhoneNumberAgentResponse{Body: phoneNumber(held)}, nil
}

// removePhoneNumberAgent sends a number's calls back to dispatch.
func (s *Server) removePhoneNumberAgent(ctx context.Context, request *removePhoneNumberAgentRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	err := s.store.PhoneNumbers.ClearAgent(ctx, customerID, request.E164)
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.E164)
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// detachPhoneNumber stops a number's callers reaching the agent, keeping the number.
func (s *Server) detachPhoneNumber(ctx context.Context, request *detachPhoneNumberRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	err := s.phone.Detach(ctx, customerID, request.E164)
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.E164)
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}
	return nil, nil
}

// placePhoneCall dials out from one of the customer's numbers.
func (s *Server) placePhoneCall(ctx context.Context, request *placePhoneCallRequest) (*placePhoneCallResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	tags := phoneTags(request.Body.Tags)

	call := phone.CallRequest{
		Owner:         routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Tags: tags},
		From:          request.Body.From,
		To:            request.Body.To,
		DetectMachine: value(request.Body.DetectVoicemail),
	}
	if request.Body.SessionId != nil {
		held, _ := conversation.SessionID(*request.Body.SessionId)
		theirs, err := s.anotherCustomersSession(ctx, customerID, held)
		if err != nil {
			return nil, err
		}
		if theirs {
			return nil, errSessionTaken
		}
		call.SessionID = held
		if s.directory != nil {
			call.Holder = s.directory.CallHolder
		}
	}
	if request.Body.RingTimeoutSeconds != nil {
		call.RingTimeout = time.Duration(*request.Body.RingTimeoutSeconds) * time.Second
	}
	if request.Body.InitialDigits != nil {
		call.InitialDigits = *request.Body.InitialDigits
	}
	if request.Body.Headers != nil {
		call.Headers = *request.Body.Headers
	}
	if request.Body.Custom != nil {
		call.Custom = *request.Body.Custom
	}

	placed, err := s.phone.Call(ctx, call)
	if failure, over := tierLimitReached(err); over {
		return nil, failure
	}
	if errors.Is(err, store.ErrCallTaken) {
		return nil, errSessionTaken
	}
	if errors.Is(err, store.ErrCallUnchecked) {
		return nil, errCallUnchecked
	}
	if dlc.SandboxMinutesSpent(err) {
		return nil, APIError{Type: ErrorTypePermission, Code: codeSandboxMinutesReached, Message: err.Error()}
	}
	if errors.Is(err, dlc.ErrRefused) || errors.Is(err, phone.ErrDestinationRefused) {
		return nil, APIError{Type: ErrorTypePermission, Code: codeCallRefused, Message: err.Error()}
	}
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.Body.From)
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, err
	}
	if err != nil {
		return nil, callFailure(s.logger, err)
	}

	return &placePhoneCallResponse{Body: PlacedCall{VendorCallId: placed.VendorCallID,
		Status:    placed.Status,
		Vendor:    &placed.Vendor,
		SessionId: &placed.SessionID}}, nil
}

// tierLimitReached is the answer to a call or a transfer its organization's tier limits refuse,
// naming the limit, and false for any other error, the gate's other refusals among them.
func tierLimitReached(err error) (APIError, bool) {
	limit := dlc.TierLimit(err)
	if limit == "" {
		return APIError{}, false
	}
	return APIError{Type: ErrorTypeInvalidRequest, Code: codeTierLimitReached, Message: err.Error(), Limit: limit}, true
}

// answerPhoneCall serves the call plan a vendor fetches when the person it called picks up.
//
// This is the one path here a telephony vendor reaches rather than a customer, so it carries
// no customer header and is authenticated by the single-use token in its own path. It serves
// that vendor's XML rather than this API's JSON, which is why it is hand-written rather than
// generated. Vendors retry on a non-2xx and some of them use POST, so both verbs answer.
func (s *Server) answerPhoneCall(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if s.phone == nil {
		writeError(w, errTelephonyNotConfigured)
		return
	}

	plan, err := s.phone.Answer(r.Context(), token)
	// Answer notes the call's app once its token resolves.
	logger := s.logger.With("app_id", activity.NotedCustomer(r.Context()))
	if err != nil {
		// The vendor is about to bridge a live call to nowhere, so this is worth a log
		// line even though there is nobody to return the detail to.
		logger.Error("could not answer a placed call", "error", err)
		writeError(w, conflict("the call with this token is not waiting for an answer"))
		return
	}

	w.Header().Set("Content-Type", plan.ContentType)
	if _, err := w.Write(plan.Body); err != nil {
		logger.Error("could not serve a call plan", "error", err)
	}
}

// callStatusLimit caps a vendor's status post, which is a form of a few hundred bytes.
const callStatusLimit = 64 << 10

// errNoCallStatus is the error for a status request with a token that no placed call uses.
var errNoCallStatus = conflict("the call with this token is not waiting for a status")

// errTelephonyNotConfigured is the error for a vendor request to a deployment without telephony.
var errTelephonyNotConfigured = notConfigured("telephony", "this deployment has no telephony")

// receiveCallStatus takes how a placed call ended from the vendor that placed it.
//
// Like answerPhoneCall it is reached by a telephony vendor rather than a customer, so it
// carries no customer header: the token made when the call was placed is the only proof.
func (s *Server) receiveCallStatus(w http.ResponseWriter, r *http.Request) {
	s.receiveVendorPost(w, r, "status", func(ctx context.Context, token, contentType string, body []byte) error {
		return s.phone.ReportStatus(ctx, token, contentType, body)
	})
}

// receiveCallMachine takes who picked up a placed call from the vendor that placed it, under
// the same proof as receiveCallStatus.
func (s *Server) receiveCallMachine(w http.ResponseWriter, r *http.Request) {
	s.receiveVendorPost(w, r, "machine report", func(ctx context.Context, token, contentType string, body []byte) error {
		return s.phone.Machine(ctx, token, contentType, body)
	})
}

// receiveVendorPost reads what a vendor posted to one of a placed call's URLs and hands it to
// take, answering the failures every such URL shares.
func (s *Server) receiveVendorPost(w http.ResponseWriter, r *http.Request, what string,
	take func(ctx context.Context, token, contentType string, body []byte) error) {
	if s.phone == nil {
		writeError(w, errTelephonyNotConfigured)
		return
	}
	body, read := readVendorPost(w, r, what)
	if !read {
		return
	}

	err := take(r.Context(), r.PathValue("token"), r.Header.Get("Content-Type"), body)
	switch {
	case errors.Is(err, phone.ErrUnknownStatus):
		writeError(w, errNoCallStatus)
	case errors.Is(err, phone.ErrUnreadableStatus):
		writeError(w, invalidRequest("the router cannot read the "+what))
	case err != nil:
		writeFailure(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// readVendorPost reads what a vendor posted to one of a placed call's URLs. It answers the request
// itself when it cannot, and says whether there is a body to go on with.
func readVendorPost(w http.ResponseWriter, r *http.Request, what string) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, callStatusLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, payloadTooLarge("the "+what+" must be 64 KiB or smaller"))
		return nil, false
	}
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the "+what))
		return nil, false
	}
	return body, true
}

// transferPhoneCall brings a human onto a call that is already happening.
func (s *Server) transferPhoneCall(ctx context.Context, request *transferPhoneCallRequest) (*transferPhoneCallResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	tags := phoneTags(request.Body.Tags)
	if err := tags.Validate(); err != nil {
		return nil, invalidRequest(err.Error())
	}

	// Several customers can share a Stream app, so the call has to be one of the caller's.
	if _, err := s.storedOrLiveSession(ctx, request.Body.SessionId); err != nil {
		return nil, err
	}

	// The human is brought into the session's call, which is named after it.
	transfer := phone.TransferRequest{
		Owner:    routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Tags: tags},
		From:     request.Body.From,
		To:       request.Body.To,
		CallID:   request.Body.SessionId,
		CallType: defaultCallType,
	}
	app, err := s.callApp(ctx, customerID, transfer.CallType, transfer.CallID)
	if err != nil {
		return nil, err
	}
	transfer.StreamApp = app

	placed, err := s.phone.Transfer(ctx, transfer)
	if failure, over := tierLimitReached(err); over {
		return nil, failure
	}
	if dlc.SandboxMinutesSpent(err) {
		return nil, APIError{Type: ErrorTypePermission, Code: codeSandboxMinutesReached, Message: err.Error()}
	}
	if errors.Is(err, dlc.ErrRefused) || errors.Is(err, phone.ErrDestinationRefused) {
		return nil, APIError{Type: ErrorTypePermission, Code: codeCallRefused, Message: err.Error()}
	}
	if isNumberNotHeld(err) {
		return nil, phoneNumberNotFound(request.Body.From)
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, err
	}
	if err != nil {
		return nil, callFailure(s.logger, err)
	}

	return &transferPhoneCallResponse{Body: PlacedCall{VendorCallId: placed.VendorCallID,
		Status: placed.Status}}, nil
}

// pressPhoneDigits presses digits on a call placed from here.
func (s *Server) pressPhoneDigits(ctx context.Context, request *pressPhoneDigitsRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}

	err := s.phone.SendDigits(ctx, customerID, request.Body.Vendor, request.VendorCallId, request.Body.Digits)
	if errors.Is(err, phone.ErrCallNotFound) {
		return nil, vendorCallNotFound(request.VendorCallId)
	}
	if errors.Is(err, phone.ErrNotImplemented) {
		// An empty vendor comes from the leg, so there is no vendor name for the message.
		named := "this vendor"
		if request.Body.Vendor != "" {
			named = fmt.Sprintf("the vendor %q", quote.Value(request.Body.Vendor))
		}
		return nil, notConfigured("telephony", "the router cannot press digits on calls of "+named+": place the call with another vendor")
	}
	if err != nil {
		return nil, phoneFailure(s.logger, err)
	}
	return nil, nil
}

// sipTrunk renders a stored trunk. The sealed password stays behind; whether there is one
// is all a caller needs.
func sipTrunk(trunk store.SIPTrunk) SipTrunk {
	return SipTrunk{
		Id: trunk.ID, Name: trunk.Name, Host: trunk.Host, Port: trunk.Port,
		Transport: trunk.Transport, Username: trunk.Username, LateOffer: trunk.LateOffer,
		Codecs: trunk.Codecs, HasPassword: trunk.HasPassword(),
		CreatedAt: trunk.CreatedAt, UpdatedAt: trunk.UpdatedAt,
	}
}

var (
	errNumberNeedsAddress = APIError{Type: ErrorTypeInvalidRequest, Code: codePhoneNumberNeedsAddress,
		Message: "the phone number needs a verified address: select another number"}
	errTrunkKeyUnavailable = unavailable("the router cannot read the trunk password of the phone number now: try again later")
	errNoKeyring           = notConfigured("phone_keyring", "this deployment cannot attach numbers of this vendor")
	errCallNoKeyring       = notConfigured("phone_keyring", "this deployment cannot place calls from numbers of this vendor")
	errPhoneVendorFailed   = APIError{Type: ErrorTypeUnavailable, Code: codePhoneVendorFailed,
		Message: "the phone vendor could not complete the request: try again"}
	errNumberSettling = APIError{Type: ErrorTypeConflict, Code: codePhoneNumberSettling,
		Message: "the phone vendor still sets up the new phone number: release it again in a minute"}
	errCallNotConfirmed = APIError{Type: ErrorTypeUnavailable, Code: codeCallNotConfirmed,
		Message: "the phone vendor did not confirm the call, so the call can still ring: do not place it again now"}
	errPhoneNoStream      = notConfigured("telephony", "this deployment has no Stream app for phone calls")
	errPhoneNotConfigured = notConfigured("telephony", "this deployment cannot do this phone operation")
	errCallHookUnpointed  = unavailable("the router could not set the call webhook of the Stream app: try again")
	// errNumberHeldElsewhere names neither the app nor the trunk that holds the number: which
	// app holds one is not the caller's to learn.
	errNumberHeldElsewhere = APIError{Type: ErrorTypeConflict, Code: codePhoneNumberHeldElsewhere,
		Message: "another app has this phone number"}
	errNumberNotAttached  = conflict("the phone number is not attached: attach it first")
	errNumberOnItsOwnCall = conflict("the phone number sends all its callers to one Stream call, where a session for each caller cannot start: attach the number again")
	errTelephonySuspended = APIError{Type: ErrorTypePermission, Code: codeTelephonySuspended,
		Message: "the telephony of this app is suspended: contact Stream support"}
	errVerificationRequired = APIError{Type: ErrorTypePermission, Code: codeVerificationRequired,
		Message: "the organization is not verified: verify it in the Stream dashboard"}
	errNotE164 = invalidRequest("e164 must be a phone number in E.164 format, for example +15551234567")
)

// phoneNumberNotFound is the error for a number that the caller does not own or that does not
// exist.
func phoneNumberNotFound(e164 string) APIError {
	return notFound(fmt.Sprintf("the phone number %q does not exist", quote.Value(e164)))
}

// sipTrunkNotFound is the error for a SIP trunk that the caller does not own or that does not
// exist.
func sipTrunkNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the SIP trunk with ID %q does not exist", quote.Value(id)))
}

// vendorCallNotFound is the error for a call that the router did not place for the caller.
func vendorCallNotFound(vendorCallID string) APIError {
	return notFound(fmt.Sprintf("the call with vendor_call_id %q does not exist", quote.Value(vendorCallID)))
}

// clientPhoneFailures are the failures of a phone operation answered in their own words, as
// the client asked for something it can change: a request the phone cannot carry out as
// asked, a number that cannot be dialled or stored, and an app the customer cannot act in. A
// deployment without Stream credentials, a vendor's credentials or settings, or sip trunks is
// notConfigured, answered by phoneFailure.
var clientPhoneFailures = []error{
	phone.ErrInvalid, phone.ErrNotDialable,
	streamapp.ErrNoIdentity, streamapp.ErrStreamAppMoved, streamapp.ErrStreamAppDisconnected, streamapp.ErrReadOnly,
}

// phoneFailure is the answer to a phone operation that failed. A vendor's own error is logged
// in full and answered without its words, which can hold an account id. A failure the client
// can fix says what to fix. Anything else, such as a database that failed, is the router's own:
// it is returned as is, which Huma answers 500 and logs with its stack.
func phoneFailure(logger *slog.Logger, err error) error {
	if errors.Is(err, phone.ErrSuspended) {
		return errTelephonySuspended
	}
	if errors.Is(err, phone.ErrVerificationRequired) {
		return errVerificationRequired
	}
	// A number, a call and a transfer are all billed, so the organization's money refuses them
	// as it refuses a model that costs money.
	if answer, refused := moneyError(err); refused {
		return answer
	}
	if errors.Is(err, phone.ErrAddressRequired) {
		logger.Info("a phone number needs an address", "error", err)
		return errNumberNeedsAddress
	}
	if errors.Is(err, phone.ErrNoSealerToCall) {
		logger.Warn("a phone call cannot be placed without a keyring", "error", phone.ErrNoSealerToCall)
		return errCallNoKeyring
	}
	if errors.Is(err, phone.ErrNoSealer) {
		// The setting to fix it is the operator's, so it stays in the log.
		logger.Warn("a phone number cannot be attached without a keyring", "error", err)
		return errNoKeyring
	}
	if errors.Is(err, phone.ErrTrunkKeyUnavailable) {
		// The cause can name the KMS key or a setting, so it stays in the log.
		logger.Error("could not open a trunk password under the app's data key", "error", err)
		return errTrunkKeyUnavailable
	}
	if errors.Is(err, phone.ErrCallHook) {
		logger.Error("could not point a Stream app's call hook", "error", err)
		return errCallHookUnpointed
	}
	if refused, ok := errors.AsType[*phone.VendorError](err); ok {
		logger.Error("a phone vendor failed", "vendor", refused.Vendor, "path", refused.Path,
			"status", refused.Status, "code", refused.Code, "message", refused.Message, "error", err)
		return errPhoneVendorFailed
	}
	if errors.Is(err, phone.ErrNoStream) {
		return errPhoneNoStream
	}
	if errors.Is(err, phone.ErrSIPTrunksDisabled) {
		return notConfigured("sip_trunks", phone.ErrSIPTrunksDisabled.Error())
	}
	if errors.Is(err, store.ErrNumberHeldElsewhere) {
		return errNumberHeldElsewhere
	}
	if errors.Is(err, phone.ErrNotConfigured) {
		// The settings it lacks name the deployment's environment: the operator's to read.
		logger.Warn("a phone operation lacks a setting of this deployment", "error", store.SafeLogText(err.Error()))
		return errPhoneNotConfigured
	}
	if errors.Is(err, store.ErrNotE164) {
		return errNotE164
	}
	for _, theirs := range clientPhoneFailures {
		if errors.Is(err, theirs) {
			return invalidRequest(err.Error())
		}
	}
	return err
}

// callFailure is phoneFailure for an operation that starts a call: the vendor may have
// placed it before its answer was lost, so the client is not told to try again.
func callFailure(logger *slog.Logger, err error) error {
	failure := phoneFailure(logger, err)
	if failure == error(errPhoneVendorFailed) {
		return errCallNotConfirmed
	}
	return failure
}

// isNumberNotHeld is the store's answer for a number the customer does not hold. A vendor's
// error is never one, whatever its words, because those are not ours to show.
func isNumberNotHeld(err error) bool {
	return errors.Is(err, store.ErrNoNumber)
}

// skipReason is why a vendor is missing from a search, in words a client may see.
func skipReason(logger *slog.Logger, skip phone.Skip) string {
	if skip.Err == nil {
		return skip.Reason
	}
	if refused, ok := errors.AsType[*phone.VendorError](skip.Err); ok {
		logger.Error("a phone vendor failed", "vendor", refused.Vendor, "path", refused.Path,
			"status", refused.Status, "code", refused.Code, "message", refused.Message, "error", skip.Err)
	} else {
		logger.Error("a phone vendor could not be reached", "vendor", skip.Vendor, "error", skip.Err)
	}
	return "the phone vendor could not complete the request"
}

// sipTrunkFailure maps the error of the phone service for a trunk ID to a status that the
// caller can act on.
func sipTrunkFailure(err error, id string) error {
	switch {
	case errors.Is(err, phone.ErrSIPTrunksDisabled):
		return notConfigured("sip_trunks", phone.ErrSIPTrunksDisabled.Error())
	case errors.Is(err, store.ErrNoSIPTrunk):
		return sipTrunkNotFound(id)
	case errors.Is(err, store.ErrNumberHeldElsewhere):
		return errNumberHeldElsewhere
	case errors.Is(err, store.ErrSIPTrunkInUse):
		return conflict(fmt.Sprintf("the SIP trunk with ID %q has phone numbers: release them first", quote.Value(id)))
	case errors.Is(err, store.ErrNumberHeld):
		return conflict("the phone number is already one of your numbers")
	case errors.Is(err, phone.ErrInvalidSIPTrunk):
		return invalidRequest(err.Error()).WithExceptionFields(phone.InvalidFields(err))
	default:
		// Anything else is this deployment's failure, not the caller's: Huma answers it 500.
		return err
	}
}

// listSipTrunks returns the calling customer's own SIP trunks.
func (s *Server) listSipTrunks(ctx context.Context, _ *listSipTrunksRequest) (*listSipTrunksResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	trunks, err := s.phone.SIPTrunks(ctx, customerID)
	if err != nil {
		return nil, sipTrunkFailure(err, "")
	}
	rendered := make([]SipTrunk, 0, len(trunks))
	for _, trunk := range trunks {
		rendered = append(rendered, sipTrunk(trunk))
	}
	return &listSipTrunksResponse{Body: rendered}, nil
}

// createSipTrunk stores one of the calling customer's own SIP trunks.
func (s *Server) createSipTrunk(ctx context.Context, request *createSipTrunkRequest) (*sipTrunkResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	body := request.Body
	settings := phone.SIPTrunkSettings{
		Name: body.Name, Host: body.Host, Username: body.Username,
	}
	// Left out, the password is nil, which the service answers "password is required".
	if body.Password != "" {
		settings.Password = &body.Password
	}
	if body.Port != nil {
		settings.Port = *body.Port
	}
	if body.Transport != nil {
		settings.Transport = *body.Transport
	}
	if body.LateOffer != nil {
		settings.LateOffer = *body.LateOffer
	}
	if body.Codecs != nil {
		settings.Codecs = *body.Codecs
	}
	trunk, err := s.phone.CreateSIPTrunk(ctx, customerID, settings)
	if err != nil {
		return nil, sipTrunkFailure(err, "")
	}
	return &sipTrunkResponse{Body: sipTrunk(trunk)}, nil
}

// getSipTrunk returns one of the calling customer's own SIP trunks.
func (s *Server) getSipTrunk(ctx context.Context, request *sipTrunkRequest) (*sipTrunkResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	trunk, err := s.phone.SIPTrunk(ctx, customerID, request.Id)
	if err != nil {
		return nil, sipTrunkFailure(err, request.Id)
	}
	return &sipTrunkResponse{Body: sipTrunk(trunk)}, nil
}

// updateSipTrunk changes what was sent and keeps the rest, the password included.
func (s *Server) updateSipTrunk(ctx context.Context, request *updateSipTrunkRequest) (*sipTrunkResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	existing, err := s.phone.SIPTrunk(ctx, customerID, request.Id)
	if err != nil {
		return nil, sipTrunkFailure(err, request.Id)
	}
	settings := phone.SettingsOf(existing)
	body := request.Body
	if body.Name != nil {
		settings.Name = *body.Name
	}
	if body.Host != nil {
		settings.Host = *body.Host
	}
	if body.Port != nil {
		settings.Port = *body.Port
	}
	if body.Transport != nil {
		settings.Transport = *body.Transport
	}
	if body.Username != nil {
		settings.Username = *body.Username
	}
	if body.LateOffer != nil {
		settings.LateOffer = *body.LateOffer
	}
	if body.Codecs != nil {
		settings.Codecs = *body.Codecs
	}
	settings.Password = body.Password
	trunk, err := s.phone.UpdateSIPTrunk(ctx, customerID, request.Id, settings)
	if err != nil {
		return nil, sipTrunkFailure(err, request.Id)
	}
	return &sipTrunkResponse{Body: sipTrunk(trunk)}, nil
}

// deleteSipTrunk removes a trunk with no numbers left on it.
func (s *Server) deleteSipTrunk(ctx context.Context, request *sipTrunkRequest) (*struct{}, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	if err := s.phone.DeleteSIPTrunk(ctx, customerID, request.Id); err != nil {
		return nil, sipTrunkFailure(err, request.Id)
	}
	return nil, nil
}

// addTrunkNumber records a number on one of the calling customer's own SIP trunks.
func (s *Server) addTrunkNumber(ctx context.Context, request *addTrunkNumberRequest) (*addTrunkNumberResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.phone == nil {
		return nil, errNoTelephony
	}
	// The service checks the tags with the number. A wrong tag gets a response with its
	// reasons, like each other field.
	number, err := s.phone.AddTrunkNumber(ctx, phone.TrunkNumber{
		Owner:   routing.Owner{CustomerID: customerID, Attribution: routing.AttributionFrom(ctx), Tags: phoneTags(request.Body.Tags)},
		TrunkID: request.Id,
		E164:    request.Body.E164,
		Country: request.Body.Country,
	})
	if err != nil {
		return nil, sipTrunkFailure(err, request.Id)
	}
	return &addTrunkNumberResponse{Body: phoneNumber(number)}, nil
}

func phoneNumber(held store.PhoneNumber) PhoneNumber {
	number := PhoneNumber{
		E164:              held.E164,
		Vendor:            held.Vendor,
		Country:           held.Country,
		Capabilities:      make([]PhoneCapability, 0, len(held.Capabilities)),
		MonthlyCostMicros: held.MonthlyCostMicros,
		PurchasedAt:       held.PurchasedAt,
		ReleasedAt:        held.ReleasedAt,
	}
	for _, capability := range held.Capabilities {
		number.Capabilities = append(number.Capabilities, PhoneCapability(capability))
	}
	if len(held.Tags) > 0 {
		tags := held.Tags
		number.Tags = &tags
	}
	if held.ConfigID != "" {
		config := held.ConfigID
		number.AgentConfigId = &config
	}
	// A number on a trunk only to place calls is not attached: its callers reach no agent.
	if held.AttachedAt != nil {
		trunk := held.StreamTrunkID
		number.StreamTrunkId = &trunk
	}
	if held.SIPTrunkID != "" {
		trunk := held.SIPTrunkID
		number.SipTrunkId = &trunk
	}
	return number
}

func phoneCapabilities(capabilities []phone.Capability) []PhoneCapability {
	rendered := make([]PhoneCapability, 0, len(capabilities))
	for _, capability := range capabilities {
		rendered = append(rendered, PhoneCapability(capability))
	}
	return rendered
}

func phoneOperations(operations []phone.Operation) []PhoneOperation {
	rendered := make([]PhoneOperation, 0, len(operations))
	for _, operation := range operations {
		rendered = append(rendered, PhoneOperation(operation))
	}
	return rendered
}

func phoneTags(tags *map[string]string) routing.Tags {
	if tags == nil {
		return nil
	}
	return routing.Tags(*tags)
}

var errSessionTaken = conflict("the session_id is already in use: set another session_id")

var errCallUnchecked = apierr.ErrCallUnchecked

var errNoTelephony = notConfigured("telephony", "this deployment has no telephony")

func (s *Server) callApp(ctx context.Context, customerID, callType, callID string) (int64, error) {
	return callapp.App(ctx, s.sessions, s.store, s.stream, customerID, callType, callID)
}

// anotherCustomersSession reports whether a session id is held by another customer, whose
// agent's call a call routed under it would join. Session ids are unique across customers.
// One nobody holds yet is not: a caller may name the session it is about to start.
func (s *Server) anotherCustomersSession(ctx context.Context, customerID, id string) (bool, error) {
	if s.sessions != nil && s.sessions.Running(customerID, id) {
		return false, nil
	}
	if s.sessions != nil && s.sessions.HeldByAnother(customerID, id) {
		return true, nil
	}
	if s.store == nil {
		return false, nil
	}
	taken, err := s.store.Sessions.Exists(ctx, id)
	if err != nil || !taken {
		return false, err
	}
	_, err = s.store.Sessions.Get(ctx, customerID, id)
	return err != nil, nil
}

// registerPhone declares the operations served in phone.go.
func (s *Server) registerPhone(route *apirouting.Router) {
	route.Get("/phone/vendors", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listPhoneVendors",
		Summary:     "List the phone vendors",
		Description: "Lists all phone vendors in the router, including the vendors that are not implemented. " +
			"For each vendor, the response shows whether it is ready to use. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The phone vendors"},
		},
		Errors: []int{http.StatusUnauthorized, http.StatusForbidden},
	}, s.listPhoneVendors))
	route.Get("/phone/numbers/available", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "searchPhoneNumbers",
		Summary:     "Search phone numbers",
		Description: "Searches the phone numbers that the vendors sell. If you set vendor, the router searches only " +
			"that vendor. Otherwise, the router searches all vendors that have credentials, and the cheapest " +
			"number is first. In a search of all vendors, skipped has each vendor that cannot apply a filter or that failed. " +
			"A client device cannot call it.",
		// Declared rather than read off the input, so the default is documented without
		// being filled in: the handler tells a parameter left out from one sent.
		Parameters: []*huma.Param{
			{Name: "limit", In: "query", Schema: &huma.Schema{Type: huma.TypeInteger, Default: 10}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The numbers for sale and the skipped vendors"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.searchPhoneNumbers))
	route.Get("/phone/numbers", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listPhoneNumbers",
		Summary:     "List the phone numbers",
		Description: "Lists your phone numbers. The newest number is first. A client device cannot call it.",
		// Declared rather than read off the input, so the default is documented without
		// being filled in: the handler tells a parameter left out from one sent.
		Parameters: []*huma.Param{
			{Name: "include_released", In: "query", Description: "If true, the list also has the released numbers.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "Your phone numbers. The newest number is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listPhoneNumbers))
	route.Post("/phone/numbers", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "buyPhoneNumber",
		Summary:     "Buy a phone number",
		Description: "Buys a phone number from a vendor. The monthly charge of the number starts. " +
			"The number must be in the US or Canada, even if you set country. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The bought number"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.buyPhoneNumber))
	route.Delete("/phone/numbers/{e164}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "releasePhoneNumber",
		Summary:     "Release a phone number",
		Description: "Gives the number back to the vendor. The monthly charge of the number stops. " +
			"If the vendor still sets up a number that you bought less than a minute ago, the response is a 409 " +
			"with the code phone_number_settling. Release the number again later. If the vendor fails for another reason, " +
			"the response is a 503 with the code phone_vendor_failed. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The number is released"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
			http.StatusConflict, http.StatusServiceUnavailable},
	}, s.releasePhoneNumber))
	route.Post("/phone/numbers/{e164}/attach", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "attachPhoneNumber",
		Summary:     "Attach a phone number",
		Description: "Makes calls to the number reach an agent. The router creates a SIP inbound trunk and a routing " +
			"rule in Stream, and sets the vendor to send the calls to them. For a number on your own SIP trunk, you set " +
			"your carrier to send the calls to sip_uri, with sip_username and sip_password. If the number is already " +
			"attached in this app, nothing changes, and the response is the current attachment. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The attachment of the number"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.attachPhoneNumber))
	route.Delete("/phone/numbers/{e164}/attach", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "detachPhoneNumber",
		Summary:     "Detach a phone number",
		Description: "Stops calls to the number from reaching an agent, and removes the agent config of the number. " +
			"The number stays yours, and its monthly charge continues. The number can still place calls. " +
			"To take calls again, attach the number. If the number is not attached, nothing changes. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The number does not take calls"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.detachPhoneNumber))
	route.Put("/phone/numbers/{e164}/agent", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setPhoneNumberAgent",
		Summary:     "Set the agent config of a phone number",
		Description: "Makes an agent config answer the calls to the number. Each caller gets a new session with the " +
			"agent config, and the router does not dispatch the calls to a worker. The agent config replaces the " +
			"agent config that the number had. If the number is not attached, the response is a 409. " +
			"If you detach or release the number, the router removes its agent config. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The phone number with its agent config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, s.setPhoneNumberAgent))
	route.Delete("/phone/numbers/{e164}/agent", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "removePhoneNumberAgent",
		Summary:     "Remove the agent config of a phone number",
		Description: "Removes the agent config of the number. The router dispatches the calls to the number to a " +
			"worker again. If the number has no agent config, nothing changes. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The number has no agent config"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.removePhoneNumberAgent))
	route.Post("/phone/calls", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "placePhoneCall",
		Summary:     "Place a phone call",
		Description: "Places an outbound call from one of your phone numbers. The vendor calls the person and connects " +
			"the answered call to the Stream call of the session. If the router refuses to call the number, the response " +
			"is a 403 with the code call_refused. An example is the number of a person who opted out. If a sandboxed app " +
			"used all its call minutes for the day, the response is a 403 with the code sandbox_minutes_reached. If the " +
			"vendor did not confirm the call, the response is a 503 with the code call_not_confirmed. The call can " +
			"still ring. Do not place it again at once. If the call of the session already has other custom data, " +
			"the response is a 400, and the phone does not ring. If the call fails after the router sets custom, " +
			"the router does not remove the data from the Stream call. Then retry with the same custom data or with " +
			"a new session. If the agent has not joined the call 10 seconds after the answer (the default), the " +
			"router ends the call. With detect_voicemail, the vendor can give no result 40 seconds after the " +
			"answer. If the person also said nothing to the agent, the router handles the call as a machine. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusAccepted,
		Responses: map[string]*huma.Response{
			"202": {Description: "The vendor places the call"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
			http.StatusServiceUnavailable},
	}, s.placePhoneCall))
	route.Post("/phone/calls/transfer", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "transferPhoneCall",
		Summary:     "Transfer a phone call",
		Description: "Adds a person to the Stream call of a session. The vendor calls the person from one of your " +
			"phone numbers, and the router routes the answered call into the Stream call of the session. The caller " +
			"stays in the call, even if the person does not answer. After the person joins, the agent can leave. " +
			"If the router refuses to call the number, the response is a 403 with the code call_refused. An example " +
			"is the number of a person who opted out. If a sandboxed app used all its call minutes for the day, the " +
			"response is a 403 with the code sandbox_minutes_reached. If the vendor did not confirm the transfer, the " +
			"response is a 503 with the code call_not_confirmed. The person can still get the call. Do not transfer " +
			"again at once. A client device cannot call it.",
		DefaultStatus: http.StatusAccepted,
		Responses: map[string]*huma.Response{
			"202": {Description: "The vendor calls the person"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
			http.StatusServiceUnavailable},
	}, s.transferPhoneCall))
	route.Post("/phone/calls/{vendor_call_id}/digits", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "pressPhoneDigits",
		Summary:     "Press digits on a phone call",
		Description: "Presses digits on an outbound call that the router placed, for example to get through a menu. " +
			"Use the vendor_call_id that the router returned when it placed the call. If the router cannot press " +
			"digits on calls of the vendor, the response is a 400. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The digits are pressed"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.pressPhoneDigits))
	sipTrunkErrors := []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusConflict}
	route.Get("/phone/trunks", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listSipTrunks",
		Summary:     "List the SIP trunks",
		Description: "Lists your own SIP trunks. Outbound calls from the numbers on a trunk go through the trunk. " +
			"The response has no passwords. If this deployment cannot store SIP trunks, the response is a 400 " +
			"with the code not_configured. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "Your SIP trunks. The newest trunk is first"}},
		Errors:    sipTrunkErrors,
	}, s.listSipTrunks))
	route.Post("/phone/trunks", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createSipTrunk",
		Summary:     "Create a SIP trunk",
		Description: "Creates one of your own SIP trunks. The router stores the password encrypted. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses:     map[string]*huma.Response{"201": {Description: "The new SIP trunk"}},
		Errors:        sipTrunkErrors,
	}, s.createSipTrunk))
	route.Get("/phone/trunks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSipTrunk",
		Summary:     "Get a SIP trunk",
		Description: "Returns one of your own SIP trunks, without its password. A client device cannot call it.",
		Responses:   map[string]*huma.Response{"200": {Description: "The SIP trunk"}},
		Errors:      sipTrunkErrors,
	}, s.getSipTrunk))
	route.Patch("/phone/trunks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "updateSipTrunk",
		Summary:     "Update a SIP trunk",
		Description: "Changes the fields of the SIP trunk that you set. If you do not set a field, its stored value " +
			"does not change. A client device cannot call it.",
		Responses: map[string]*huma.Response{"200": {Description: "The updated SIP trunk"}},
		Errors:    sipTrunkErrors,
	}, s.updateSipTrunk))
	route.Delete("/phone/trunks/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "deleteSipTrunk",
		Summary:     "Delete a SIP trunk",
		Description: "Deletes the SIP trunk. If phone numbers are on the trunk, the response is a 409: release the " +
			"numbers first. A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses:     map[string]*huma.Response{"204": {Description: "The SIP trunk is deleted"}},
		Errors:        sipTrunkErrors,
	}, s.deleteSipTrunk))
	route.Post("/phone/trunks/{id}/numbers", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "addTrunkNumber",
		Summary:     "Add a phone number to a SIP trunk",
		Description: "Adds a phone number that is on your own SIP trunk. The router buys nothing. The number gets " +
			"the vendor sip_trunk, and outbound calls from the number go through the trunk. The carrier of the " +
			"trunk decides if the number is yours when the number places a call. To remove the number, use " +
			"releasePhoneNumber. If another app has the number in the same Stream app, the response is a 409 with " +
			"the code phone_number_held_elsewhere. A call or a transfer from the number gets the same 409 if " +
			"another app in the same Stream app buys the number later. A client device cannot call it.",
		DefaultStatus: http.StatusCreated,
		Responses:     map[string]*huma.Response{"201": {Description: "The phone number on the SIP trunk"}},
		Errors:        sipTrunkErrors,
	}, s.addTrunkNumber))
}

type listPhoneVendorsRequest struct{}

type listPhoneVendorsResponse struct {
	Body []PhoneVendor `nullable:"false"`
}

type searchPhoneNumbersRequest struct {
	Vendor             optionalParam[string]            `query:"vendor" doc:"The vendor to search. By default, the router searches all vendors that have credentials."`
	Country            string                           `query:"country" doc:"The ISO 3166-1 alpha-2 code of the country. Available countries: \"US\", \"CA\"." required:"true"`
	AreaCode           optionalParam[string]            `query:"area_code"`
	Contains           optionalParam[string]            `query:"contains" doc:"Digits that the number must contain at any position."`
	Prefix             optionalParam[string]            `query:"prefix" doc:"Digits that the number must start with, after the country calling code."`
	Locality           optionalParam[string]            `query:"locality" doc:"A city, a region or a rate center."`
	AdministrativeArea optionalParam[string]            `query:"administrative_area" doc:"A US state or a Canadian province."`
	NumberType         optionalParam[PhoneNumberType]   `query:"number_type"`
	Features           optionalParam[[]PhoneCapability] `query:"features,explode" doc:"The capabilities that each number must have. To set more than one, repeat the parameter. Each number always has voice."`
	Limit              optionalParam[int]               `query:"limit"`
}

type searchPhoneNumbersResponse struct {
	Body NumberSearchResult
}

type listPhoneNumbersRequest struct {
	IncludeReleased optionalParam[bool] `query:"include_released" doc:"If true, the list also has the released numbers."`
}

type listPhoneNumbersResponse struct {
	Body []PhoneNumber `nullable:"false"`
}

type buyPhoneNumberRequest struct {
	Body BuyNumberRequest
}

type buyPhoneNumberResponse struct {
	Body PhoneNumber
}

type releasePhoneNumberRequest struct {
	E164 string `path:"e164" doc:"The phone number in E.164 format, for example +15551234567."`
}

type detachPhoneNumberRequest struct {
	E164 string `path:"e164" doc:"The phone number in E.164 format, for example +15551234567."`
}

type setPhoneNumberAgentRequest struct {
	E164 string `path:"e164" doc:"The phone number in E.164 format, for example +15551234567."`
	Body SetNumberAgentRequest
}

type setPhoneNumberAgentResponse struct {
	Body PhoneNumber
}

type removePhoneNumberAgentRequest struct {
	E164 string `path:"e164" doc:"The phone number in E.164 format, for example +15551234567."`
}

type attachPhoneNumberRequest struct {
	E164 string `path:"e164"`
	Body *AttachNumberRequest
}

type attachPhoneNumberResponse struct {
	Body AttachedNumber
}

type placePhoneCallRequest struct {
	Body PlaceCallRequest
}

type placePhoneCallResponse struct {
	Body PlacedCall
}

type transferPhoneCallRequest struct {
	Body TransferCallRequest
}

type transferPhoneCallResponse struct {
	Body PlacedCall
}

type pressPhoneDigitsRequest struct {
	VendorCallId string `path:"vendor_call_id"`
	Body         PressDigitsRequest
}

type listSipTrunksRequest struct{}

type listSipTrunksResponse struct {
	Body []SipTrunk `nullable:"false"`
}

type createSipTrunkRequest struct {
	Body CreateSipTrunkRequest
}

type sipTrunkRequest struct {
	Id string `path:"id"`
}

type updateSipTrunkRequest struct {
	Id   string `path:"id"`
	Body UpdateSipTrunkRequest
}

type sipTrunkResponse struct {
	Body SipTrunk
}

type addTrunkNumberRequest struct {
	Id   string `path:"id"`
	Body AddTrunkNumberRequest
}

type addTrunkNumberResponse struct {
	Body PhoneNumber
}

// AddTrunkNumberRequest is the AddTrunkNumberRequest schema.
type AddTrunkNumberRequest struct {
	Country string             `json:"country,omitempty" doc:"The ISO 3166-1 alpha-2 code of the country of the number. You must set it."`
	E164    string             `json:"e164,omitempty" doc:"The phone number in E.164 format, for example +15551234567. You must set it."`
	Tags    *map[string]string `json:"tags,omitempty" doc:"Your cost labels for the number."`
}

// AttachNumberRequest is the AttachNumberRequest schema.
type AttachNumberRequest struct {
	AllowedIps *[]string `json:"allowed_ips,omitempty" doc:"The signaling addresses of the vendor, as IP addresses or CIDR blocks."`
}

// SetNumberAgentRequest is the SetNumberAgentRequest schema.
type SetNumberAgentRequest struct {
	Agent    *string `json:"agent,omitempty" doc:"The name of the agent config. Set agent or config_id. You cannot set both agent and config_id."`
	ConfigId *string `json:"config_id,omitempty" doc:"The ID of the agent config. Set agent or config_id. You cannot set both agent and config_id."`
}

// AttachedNumber is the AttachedNumber schema.
type AttachedNumber struct {
	AgentConfigId *string `json:"agent_config_id,omitempty" doc:"The ID of the agent config that answers the calls to the number. It is absent if the router dispatches the calls to a worker."`
	RouteId       string  `json:"route_id"`
	SipPassword   *string `json:"sip_password,omitempty" doc:"The password your carrier uses to sign in to the Stream trunk. Set it at your carrier together with sip_username. It is set only for a number on your own SIP trunk. An attach of a number that is already attached does not return it, so save it and keep it secret."`
	SipUri        string  `json:"sip_uri" doc:"The SIP URI that the vendor sends the calls to: the Stream trunk with the number as the user part, for example sip:+15125551234@sip.stream-io-api.com. For a number on your own SIP trunk, set your carrier to send the calls to this URI."`
	SipUsername   *string `json:"sip_username,omitempty" doc:"The username your carrier uses to sign in to the Stream trunk. Set it at your carrier together with sip_password. It is set only for a number on your own SIP trunk."`
	TrunkId       string  `json:"trunk_id"`
}

// AvailableNumber is the AvailableNumber schema.
type AvailableNumber struct {
	Capabilities      []PhoneCapability `json:"capabilities" nullable:"false"`
	Country           string            `json:"country"`
	E164              string            `json:"e164" example:"+15125551234"`
	Locality          *string           `json:"locality,omitempty"`
	MonthlyCostMicros *int64            `json:"monthly_cost_micros,omitempty" doc:"The monthly cost in millionths of a dollar. It is absent if the vendor gives no price."`
	NumberType        *PhoneNumberType  `json:"number_type,omitempty"`
	Region            *string           `json:"region,omitempty"`
	Vendor            string            `json:"vendor" doc:"The vendor that sells the number. Buy the number from this vendor." example:"telnyx"`
}

// BuyNumberRequest is the BuyNumberRequest schema.
type BuyNumberRequest struct {
	Country *string            `json:"country,omitempty" doc:"The country of the number, from the search result. Some vendors need it to buy the number. Available countries: \"US\", \"CA\"." example:"US"`
	E164    string             `json:"e164" example:"+15125551234"`
	Tags    *map[string]string `json:"tags,omitempty" doc:"Your cost labels for the purchase."`
	Vendor  string             `json:"vendor" example:"twilio"`
}

// The trunk request fields are optional in the schema and checked by the phone service
// instead, so a missing or wrong field is answered with its reasons like every
// other problem with a trunk, rather than by the schema validator in its own words.

// CreateSipTrunkRequest is the CreateSipTrunkRequest schema.
type CreateSipTrunkRequest struct {
	Codecs    *[]string `json:"codecs,omitempty" doc:"The audio codecs, in order of preference. Available codecs: \"PCMU\", \"PCMA\", \"G722\". Defaults to [\"PCMU\", \"PCMA\"]."`
	Host      string    `json:"host,omitempty" doc:"The hostname of the trunk, without \"sip:\" or a port, for example example.pstn.twilio.com. An IP address must be public. You must set it."`
	LateOffer *bool     `json:"late_offer,omitempty" doc:"If true, the trunk accepts an INVITE without SDP."`
	Name      string    `json:"name,omitempty" doc:"The name of the trunk. You must set it."`
	Password  string    `json:"password,omitempty" doc:"The password of the trunk. The router stores it encrypted and does not return it. You must set it."`
	Port      *int      `json:"port,omitempty" doc:"The SIP port of the trunk. It must be 1 or higher and 65535 or lower. Defaults to 5060."`
	Transport *string   `json:"transport,omitempty" doc:"The SIP transport. Available transports: \"udp\", \"tcp\", \"tls\". Defaults to \"tcp\"."`
	Username  string    `json:"username,omitempty" doc:"The username of the trunk. You must set it."`
}

// NumberSearchResult is the NumberSearchResult schema.
type NumberSearchResult struct {
	Numbers []AvailableNumber `json:"numbers" doc:"The numbers for sale. In a search of all vendors, the cheapest number is first." nullable:"false"`
	Skipped []SkippedVendor   `json:"skipped" doc:"The vendors that the search does not include, each with the reason." nullable:"false"`
}

// PhoneCapability What a number can carry. The names are Telnyx's feature names, because they are the widest vocabulary any of these vendors offers.
type PhoneCapability string

// Defines values for PhoneCapability.
const (
	PhoneCapabilityEmergency        PhoneCapability = "emergency"
	PhoneCapabilityFax              PhoneCapability = "fax"
	PhoneCapabilityHdVoice          PhoneCapability = "hd_voice"
	PhoneCapabilityInternationalSms PhoneCapability = "international_sms"
	PhoneCapabilityLocalCalling     PhoneCapability = "local_calling"
	PhoneCapabilityMms              PhoneCapability = "mms"
	PhoneCapabilitySms              PhoneCapability = "sms"
	PhoneCapabilityVoice            PhoneCapability = "voice"
)

// Valid indicates whether the value is a known member of the PhoneCapability enum.
func (e PhoneCapability) Valid() bool {
	switch e {
	case PhoneCapabilityEmergency:
		return true
	case PhoneCapabilityFax:
		return true
	case PhoneCapabilityHdVoice:
		return true
	case PhoneCapabilityInternationalSms:
		return true
	case PhoneCapabilityLocalCalling:
		return true
	case PhoneCapabilityMms:
		return true
	case PhoneCapabilitySms:
		return true
	case PhoneCapabilityVoice:
		return true
	default:
		return false
	}
}

func (PhoneCapability) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "PhoneCapability", "A capability of a phone number.", "voice", "sms", "mms", "fax", "emergency", "hd_voice", "international_sms", "local_calling")
}

// PhoneNumber is the PhoneNumber schema.
type PhoneNumber struct {
	AgentConfigId     *string            `json:"agent_config_id,omitempty" doc:"The ID of the agent config that answers the calls to the number. It is absent if the router dispatches the calls to a worker."`
	Capabilities      []PhoneCapability  `json:"capabilities" nullable:"false"`
	Country           string             `json:"country"`
	E164              string             `json:"e164"`
	MonthlyCostMicros int64              `json:"monthly_cost_micros"`
	PurchasedAt       time.Time          `json:"purchased_at"`
	ReleasedAt        *time.Time         `json:"released_at,omitempty" nullable:"true"`
	SipTrunkId        *string            `json:"sip_trunk_id,omitempty" doc:"The ID of your own SIP trunk that outbound calls from the number go through. It is absent if the vendor is not sip_trunk."`
	StreamTrunkId     *string            `json:"stream_trunk_id,omitempty" doc:"The ID of the Stream SIP trunk that calls to the number arrive on. It is absent if the number is not attached."`
	Tags              *map[string]string `json:"tags,omitempty" doc:"Your cost labels for the number."`
	Vendor            string             `json:"vendor"`
}

// PhoneNumberType What kind of number it is, which decides who pays for the call.
type PhoneNumberType string

// Defines values for PhoneNumberType.
const (
	Local    PhoneNumberType = "local"
	Mobile   PhoneNumberType = "mobile"
	TollFree PhoneNumberType = "toll_free"
)

// Valid indicates whether the value is a known member of the PhoneNumberType enum.
func (e PhoneNumberType) Valid() bool {
	switch e {
	case Local:
		return true
	case Mobile:
		return true
	case TollFree:
		return true
	default:
		return false
	}
}

func (PhoneNumberType) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "PhoneNumberType", "The type of a phone number.", "local", "toll_free", "mobile")
}

// PhoneOperation is the PhoneOperation schema.
type PhoneOperation string

// Defines values for PhoneOperation.
const (
	PhoneOperationAttach     PhoneOperation = "attach"
	PhoneOperationBuy        PhoneOperation = "buy"
	PhoneOperationDial       PhoneOperation = "dial"
	PhoneOperationRelease    PhoneOperation = "release"
	PhoneOperationSearch     PhoneOperation = "search"
	PhoneOperationSendDigits PhoneOperation = "send_digits"
)

// Valid indicates whether the value is a known member of the PhoneOperation enum.
func (e PhoneOperation) Valid() bool {
	switch e {
	case PhoneOperationAttach:
		return true
	case PhoneOperationBuy:
		return true
	case PhoneOperationDial:
		return true
	case PhoneOperationRelease:
		return true
	case PhoneOperationSearch:
		return true
	case PhoneOperationSendDigits:
		return true
	default:
		return false
	}
}

func (PhoneOperation) Schema(registry huma.Registry) *huma.Schema {
	ref := namedEnum(registry, "PhoneOperation", "", "search", "buy", "release", "attach", "dial", "send_digits")
	registry.Map()["PhoneOperation"].Extensions = map[string]any{"x-enum-varnames": []any{"PhoneOperationSearch", "PhoneOperationBuy", "PhoneOperationRelease", "PhoneOperationAttach", "PhoneOperationDial", "PhoneOperationSendDigits"}}
	return ref
}

// PhoneVendor is the PhoneVendor schema.
type PhoneVendor struct {
	Capabilities       []PhoneCapability `json:"capabilities" nullable:"false"`
	Implemented        bool              `json:"implemented" doc:"If true, the router has an implementation for the vendor."`
	MissingCredentials *[]string         `json:"missing_credentials,omitempty" doc:"The environment variables of the vendor that this deployment does not set."`
	Operations         *[]PhoneOperation `json:"operations,omitempty" doc:"The operations that the router can do with the vendor."`
	Ready              bool              `json:"ready" doc:"If true, the vendor is implemented and has all the credentials that it needs."`
	Vendor             string            `json:"vendor" example:"twilio"`
}

// PlaceCallRequest is the PlaceCallRequest schema.
type PlaceCallRequest struct {
	DetectVoicemail    *bool              `json:"detect_voicemail,omitempty" doc:"If true, the vendor of the number reports whether an answering machine answers the call. For a machine, the agent does the action in the phone.voicemail field of the session. A vendor that cannot detect machines ignores it. For such a vendor and for your own SIP trunk, the router decides from the first words on the call whether a machine answers. The router does this only if the session sets phone.voicemail and phone.vendor_call_id."`
	Custom             *map[string]string `json:"custom,omitempty" doc:"Custom data for the Stream call. The agent in the call can read it. It must not have the key phone_number. If the call of the session has no custom data, for example a call that an agent made, the call gets this custom data."`
	From               string             `json:"from" doc:"One of your phone numbers. The person sees this number."`
	Headers            *map[string]string `json:"headers,omitempty" doc:"Custom SIP headers for the call to the person. If the vendor cannot send SIP headers, the response is a 400."`
	InitialDigits      *string            `json:"initial_digits,omitempty" doc:"Digits to press after the person answers, for example \"ww1234#\" to get to an extension. w is a short pause and W is a long pause. It must have 32 characters or fewer. If the vendor cannot press digits at the answer, the response is a 400."`
	RingTimeoutSeconds *int               `json:"ring_timeout_seconds,omitempty" doc:"The time in seconds that the phone rings before the vendor stops the call. It must be 0 or higher. By default, the phone rings for the default time of the vendor. If the vendor cannot set a ring time, the response is a 400."`
	SessionId          *string            `json:"session_id,omitempty" doc:"The ID of the session for the call. The router routes the answered call into the Stream call agent:<session_id>. Start the session with this ID and start_voice. It must have only letters, digits, _ and -, and 64 characters or fewer. By default, the router makes a new ID."`
	Tags               *map[string]string `json:"tags,omitempty"`
	To                 string             `json:"to"`
}

func (*PlaceCallRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["ring_timeout_seconds"].Format = ""
	return schema
}

// Resolve checks tags, session_id format, ring_timeout_seconds and reserved custom keys.
func (r *PlaceCallRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	var sessionID, ringTimeout, custom *huma.ErrorDetail
	if r.SessionId != nil {
		if _, ok := conversation.SessionID(*r.SessionId); !ok {
			sessionID = invalid(prefix, "session_id", "must have only letters, digits, _ and -, and 64 characters or fewer", nil)
		}
	}
	if r.RingTimeoutSeconds != nil && *r.RingTimeoutSeconds < 0 {
		ringTimeout = invalid(prefix, "ring_timeout_seconds", "must be 0 or higher", *r.RingTimeoutSeconds)
	}
	if r.Custom != nil {
		// The call hook hands a call naming a number to the agent of whoever holds it.
		if _, named := (*r.Custom)[phone.NumberKey]; named {
			custom = invalid(prefix, "custom", fmt.Sprintf("must not have the key %q", phone.NumberKey), nil)
		}
	}
	return problems(tagsProblem(prefix, r.Tags), sessionID, ringTimeout, custom)
}

// PlacedCall is the PlacedCall schema.
type PlacedCall struct {
	SessionId    *string `json:"session_id,omitempty" doc:"The ID of the session for the call. The router routes the answered call into the Stream call agent:<session_id>. Start the session with this ID and start_voice, or the person hears nothing. If the agent has not joined the call 10 seconds after the answer (the default), the router ends the call."`
	Status       string  `json:"status" doc:"The status of the call from the vendor, for example \"queued\"."`
	Vendor       *string `json:"vendor,omitempty" doc:"The vendor that places the call."`
	VendorCallId string  `json:"vendor_call_id"`
}

// PressDigitsRequest is the PressDigitsRequest schema.
type PressDigitsRequest struct {
	Digits string `json:"digits" doc:"The digits to press. Available keys: 0-9, A-D, *, #. w is a short pause and W is a long pause."`
	Vendor string `json:"vendor" doc:"The vendor of the call, for example \"telnyx\"."`
}

// SipTrunk is the SipTrunk schema.
type SipTrunk struct {
	Codecs      []string  `json:"codecs" nullable:"false" doc:"The audio codecs of the trunk, in order of preference."`
	CreatedAt   time.Time `json:"created_at"`
	HasPassword bool      `json:"has_password" doc:"If true, the trunk has a stored password. The response never contains the password. A trunk without a password cannot place calls."`
	Host        string    `json:"host" doc:"The hostname of the trunk, without \"sip:\" or a port."`
	Id          string    `json:"id"`
	LateOffer   bool      `json:"late_offer" doc:"If true, the trunk accepts an INVITE without SDP."`
	Name        string    `json:"name"`
	Port        int       `json:"port"`
	Transport   string    `json:"transport" enum:"udp,tcp,tls"`
	UpdatedAt   time.Time `json:"updated_at"`
	Username    string    `json:"username"`
}

// SkippedVendor is the SkippedVendor schema.
type SkippedVendor struct {
	Reason string `json:"reason" example:"the vendor cannot search by administrative_area"`
	Vendor string `json:"vendor" example:"twilio"`
}

// TransferCallRequest is the TransferCallRequest schema.
type TransferCallRequest struct {
	From      string             `json:"from" doc:"One of your phone numbers. The person sees this number."`
	SessionId string             `json:"session_id" doc:"The ID of the session. The router adds the person to the Stream call of the session."`
	Tags      *map[string]string `json:"tags,omitempty"`
	To        string             `json:"to" doc:"The phone number of the person to add to the call. To transfer to a SIP address, set it as sip_uri in a SIP destination of the agent config."`
}

// Validate refuses a SIP address in to, since only a transfer destination of an agent config can
// hold one.
func (r *TransferCallRequest) Validate(context.Context) error {
	if !sipuri.Is(r.To) {
		return nil
	}
	return field.List(field.Invalid("to", "must be a phone number in E.164 format: to transfer to a SIP address, "+
		"set it as sip_uri in a SIP destination of the agent config", nil)).Err()
}

// UpdateSipTrunkRequest is the UpdateSipTrunkRequest schema. Every field left out keeps
// what the trunk has.
type UpdateSipTrunkRequest struct {
	Codecs    *[]string `json:"codecs,omitempty"`
	Host      *string   `json:"host,omitempty"`
	LateOffer *bool     `json:"late_offer,omitempty"`
	Name      *string   `json:"name,omitempty"`
	Password  *string   `json:"password,omitempty" doc:"The password of the trunk. The router stores it encrypted and does not return it."`
	Port      *int      `json:"port,omitempty"`
	Transport *string   `json:"transport,omitempty" doc:"The SIP transport. Available transports: \"udp\", \"tcp\", \"tls\"."`
	Username  *string   `json:"username,omitempty"`
}
