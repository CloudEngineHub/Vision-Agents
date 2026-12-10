// Package dlc is what an app has to prove before its numbers may text and call at volume:
// who it is, what it sends, and that people who said stop are not reached again.
//
// A use case is reviewed twice. Stream reads it first, so a vendor is only ever sent one
// that will pass, and the vendor's registry then approves it as a 10DLC campaign. Until one
// is approved a hosted app is sandboxed (see Gate).
package dlc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// Where a use case stands.
const (
	Draft            = "draft"
	Submitted        = "submitted"
	ChangesRequested = "changes_requested"
	Rejected         = "rejected"
	VendorPending    = "vendor_pending"
	Approved         = "approved"
	VendorRejected   = "vendor_rejected"
)

// Statuses are every status, in the order a use case moves through them.
var Statuses = []string{Draft, Submitted, ChangesRequested, Rejected, VendorPending, Approved, VendorRejected}

// Who moved a use case.
const (
	ActorApp    = "app"
	ActorStaff  = "staff"
	ActorVendor = "vendor"
)

// What Stream's reviewer decided.
const (
	Approve        = "approve"
	Reject         = "reject"
	RequestChanges = "request_changes"
)

// The channels a recipient may opt out of, besides store.OptOutAll.
const (
	SMS      = "sms"
	Voice    = "voice"
	WhatsApp = "whatsapp"
	IMessage = "imessage"
)

// OptOutChannels are the channels an opt-out may name.
var OptOutChannels = []string{SMS, Voice, WhatsApp, IMessage, store.OptOutAll}

// ErrInvalid is a profile or use case that cannot be submitted or saved as it is.
var ErrInvalid = errors.New("dlc: invalid")

// ErrLocked is a use case whose status does not allow what was asked.
var ErrLocked = errors.New("dlc: the use case cannot do that in its status")

// ErrRefused is a text or call the gate would not let through.
var ErrRefused = errors.New("dlc: refused")

// marked is an error that also counts as kind (ErrInvalid or ErrLocked) and has the message of
// err, so the caller reads the text without a prefix for the kind.
type marked struct{ err, kind error }

func (e marked) Error() string   { return e.err.Error() }
func (e marked) Unwrap() []error { return []error{e.err, e.kind} }

// ErrNotCarriedOut is a request the vendor did not carry out: it answered refusing it, or the
// request never reached it. A registration so failed registered nothing, and may be asked for
// again.
var ErrNotCarriedOut = errors.New("dlc: the vendor did not carry out the request")

// ErrUnpaid is a text, call or number refused because the organization may not pay for it.
// The refusal it wraps says why: suspended, out of credit, or past a spend limit.
var ErrUnpaid = errors.New("dlc: the organization may not pay for this")

// Editable reports whether an app may still change a use case in status.
func Editable(status string) bool {
	return status == Draft || status == ChangesRequested || status == VendorRejected
}

// Deletable reports whether an app may delete a use case in status: not once the vendor
// holds it.
func Deletable(status string) bool {
	return status != VendorPending && status != Approved
}

// Registrar is a vendor that registers brands and 10DLC campaigns.
type Registrar interface {
	// Name is the vendor, as a number's vendor is named.
	Name() string
	RegisterBrand(ctx context.Context, profile store.BusinessProfile) (Brand, error)
	Brand(ctx context.Context, brandID string) (Brand, error)
	// RegisterCampaign registers a use case under a brand, reporting on hookURL, with the use
	// case's id as its reference where the vendor keeps one (CampaignFinder).
	RegisterCampaign(ctx context.Context, brandID string, useCase store.UseCase, hookURL string) (Campaign, error)
	Campaign(ctx context.Context, campaignID string) (Campaign, error)
	// AssignNumber makes a number send as a campaign.
	AssignNumber(ctx context.Context, campaignID, e164 string) error
	// VerifyHook checks a delivery to the hook was signed by the vendor.
	VerifyHook(header http.Header, body []byte, now time.Time) error
	// HookSubject is the campaign, or failing that the brand, a delivery is about.
	HookSubject(body []byte) (campaignID, brandID string)
}

// CampaignFinder is a registrar that can find a campaign by the reference RegisterCampaign
// registered it with, the use case's id, which settles a registration whose answer was lost.
type CampaignFinder interface {
	// FindCampaign returns the campaign registered under brandID with reference, and false
	// when the vendor holds none.
	FindCampaign(ctx context.Context, brandID, reference string) (Campaign, bool, error)
}

// Outcome is where a vendor's word for a brand or campaign leaves it.
type Outcome int

const (
	Pending Outcome = iota
	Accepted
	Failed
)

// Brand is a business as a vendor registered it.
type Brand struct {
	ID      string
	Status  string
	Outcome Outcome
	Raw     []byte
}

// Campaign is a use case as a vendor registered it.
type Campaign struct {
	ID      string
	Status  string
	Outcome Outcome
	Raw     []byte
}

// ValidateProfile reports what a profile is missing before a use case may be submitted on it.
func ValidateProfile(profile store.BusinessProfile) error {
	var missing []string
	fields := map[string]string{}
	for name, value := range map[string]string{
		"legal_business_name":           profile.LegalBusinessName,
		"legal_entity_type":             profile.LegalEntityType,
		"organization_type":             profile.OrganizationType,
		"business_registration_country": profile.RegistrationCountry,
		"website_url":                   profile.WebsiteURL,
		"industry":                      profile.Industry,
		"authorized_contact_email":      profile.ContactEmail,
		"authorized_contact_phone":      profile.ContactPhone,
		"registered_address.street":     profile.Address.Street,
		"registered_address.city":       profile.Address.City,
		"registered_address.country":    profile.Address.Country,
	} {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
			fields[name] = enterAValue
		}
	}
	if profile.LegalEntityType != "sole_proprietor" && profile.TaxID == "" {
		missing = append(missing, "tax_id")
		fields["tax_id"] = enterAValue
	}
	if profile.LegalEntityType == "sole_proprietor" && (profile.ContactFirstName == "" || profile.ContactLastName == "") {
		missing = append(missing, "authorized_contact_first_name and authorized_contact_last_name")
		if profile.ContactFirstName == "" {
			fields["authorized_contact_first_name"] = enterAValue
		}
		if profile.ContactLastName == "" {
			fields["authorized_contact_last_name"] = enterAValue
		}
	}
	if profile.OrganizationType == "public" && profile.StockSymbol == "" {
		missing = append(missing, "stock_symbol")
		fields["stock_symbol"] = enterAValue
	}
	return missingFields("the business profile", "business_profile", missing, fields)
}

// ValidateUseCase reports what a use case is missing before it may be submitted.
func ValidateUseCase(useCase store.UseCase) error {
	var missing []string
	fields := map[string]string{}
	if useCase.UseCaseType == "" {
		missing = append(missing, "use_case_type")
		fields["use_case_type"] = enterAValue
	}
	if len(strings.TrimSpace(useCase.Description)) < 40 {
		missing = append(missing, "description with 40 or more characters")
		fields["description"] = "Use 40 characters or more."
	}
	if len(strings.TrimSpace(useCase.MessageFlow)) < 40 {
		missing = append(missing, "message_flow with 40 or more characters")
		fields["message_flow"] = "Use 40 characters or more."
	}
	if len(useCase.MessageSamples) < 2 || slices.ContainsFunc(useCase.MessageSamples, func(sample string) bool {
		return len(strings.TrimSpace(sample)) < 20
	}) {
		missing = append(missing, "2 or more message_samples with 20 or more characters each")
		fields["message_samples"] = "Add 2 or more samples, each with 20 characters or more."
	}
	if useCase.HelpMessage == "" {
		missing = append(missing, "help_message")
		fields["help_message"] = enterAValue
	}
	if useCase.OptOutMessage == "" {
		missing = append(missing, "opt_out_message")
		fields["opt_out_message"] = enterAValue
	}
	return missingFields(fmt.Sprintf("the use case with ID %q", useCase.ID), "use_case", missing, fields)
}

// enterAValue is the text for a field that is empty.
const enterAValue = "Enter a value."

// invalidFields is an ErrInvalid that also stores a sentence for a person for each field that has
// a problem. A key starts with the object that has the field (business_profile.tax_id), because a
// submit refuses the profile and the use case in one answer.
type invalidFields struct {
	error
	fields map[string]string
}

func (e invalidFields) Unwrap() error { return e.error }

func missingFields(what, object string, missing []string, fields map[string]string) error {
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	keyed := make(map[string]string, len(fields))
	for name, sentence := range fields {
		keyed[object+"."+name] = sentence
	}
	return stack.Wrap(invalidFields{marked{fmt.Errorf("%s is not complete: set %s", what, strings.Join(missing, ", ")), ErrInvalid}, keyed})
}

// InvalidFields returns a sentence for a person for each field that has a problem. It reads the
// ErrInvalid refusals in err and in every error that err joins.
func InvalidFields(err error) map[string]string {
	fields := map[string]string{}
	var walk func(error)
	walk = func(err error) {
		switch e := err.(type) {
		case invalidFields:
			maps.Copy(fields, e.fields)
		case interface{ Unwrap() []error }:
			for _, inner := range e.Unwrap() {
				walk(inner)
			}
		case interface{ Unwrap() error }:
			walk(e.Unwrap())
		}
	}
	walk(err)
	return fields
}
