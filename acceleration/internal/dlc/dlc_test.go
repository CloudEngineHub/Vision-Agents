package dlc

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

type DLCSuite struct {
	suite.Suite
}

func TestDLCSuite(t *testing.T) {
	suite.Run(t, new(DLCSuite))
}

func (s *DLCSuite) TestAUseCaseMissingWhatTheRegistryAsksForIsNotSubmittable() {
	err := ValidateUseCase(store.UseCase{UseCaseType: "CUSTOMER_CARE", MessageSamples: []string{"hi"}})
	s.ErrorIs(err, ErrInvalid)
	s.ErrorContains(err, "message_samples")
	s.ErrorContains(err, "opt_out_message")
}

func (s *DLCSuite) TestACompleteUseCaseIsSubmittable() {
	s.NoError(ValidateUseCase(store.UseCase{
		UseCaseType:    "CUSTOMER_CARE",
		Description:    "Order updates and support replies for Acme customers who wrote in.",
		MessageFlow:    "Customers opt in by ticking a box on the checkout page at acme.example.",
		MessageSamples: []string{"Your order 123 has shipped.", "Reply HELP for help, STOP to stop."},
		HelpMessage:    "Acme support: help@acme.example",
		OptOutMessage:  "You will receive no more messages from Acme.",
	}))
}

// A sole proprietor has no tax id to give, and a public company has a ticker to.
func (s *DLCSuite) TestWhatAProfileNeedsDependsOnWhatKindOfBusinessItIs() {
	sole := store.BusinessProfile{LegalEntityType: "sole_proprietor"}
	public := store.BusinessProfile{LegalEntityType: "corporation", OrganizationType: "public"}
	s.NotContains(ValidateProfile(sole).Error(), "tax_id")
	s.ErrorContains(ValidateProfile(sole), "authorized_contact_first_name")
	s.ErrorContains(ValidateProfile(public), "tax_id")
	s.ErrorContains(ValidateProfile(public), "stock_symbol")
}

func (s *DLCSuite) TestOnlyAUseCaseTheVendorDoesNotHoldMayBeEditedOrDeleted() {
	s.True(Editable(ChangesRequested))
	s.False(Editable(Submitted))
	s.False(Deletable(VendorPending))
	s.True(Deletable(Rejected))
}

func (s *DLCSuite) TestInvalidFieldsListsTheMissingFieldsOfAProfileAndAUseCase() {
	fields := InvalidFields(errors.Join(ValidateProfile(store.BusinessProfile{}), ValidateUseCase(store.UseCase{})))

	s.Equal("Enter a value.", fields["business_profile.legal_business_name"])
	s.Equal("Enter a value.", fields["business_profile.registered_address.city"])
	s.Equal("Enter a value.", fields["use_case.use_case_type"])
	s.Equal("Use 40 characters or more.", fields["use_case.description"])
	s.Equal("Add 2 or more samples, each with 20 characters or more.", fields["use_case.message_samples"])
	s.NotContains(fields, "legal_business_name")
	s.NotContains(fields, "description")
}

func (s *DLCSuite) TestASoleProprietorGetsAnErrorOnlyAtTheEmptyNameField() {
	noLast := InvalidFields(ValidateProfile(store.BusinessProfile{LegalEntityType: "sole_proprietor", ContactFirstName: "Ann"}))
	noFirst := InvalidFields(ValidateProfile(store.BusinessProfile{LegalEntityType: "sole_proprietor", ContactLastName: "Lee"}))
	noName := InvalidFields(ValidateProfile(store.BusinessProfile{LegalEntityType: "sole_proprietor"}))

	s.Equal("Enter a value.", noLast["business_profile.authorized_contact_last_name"])
	s.NotContains(noLast, "business_profile.authorized_contact_first_name")
	s.Equal("Enter a value.", noFirst["business_profile.authorized_contact_first_name"])
	s.NotContains(noFirst, "business_profile.authorized_contact_last_name")
	s.Contains(noName, "business_profile.authorized_contact_first_name")
	s.Contains(noName, "business_profile.authorized_contact_last_name")
}

// The country check needs no store or Redis, so this runs in the untagged unit tests on CI.
func (s *DLCSuite) TestOnlyAVoiceLegToASipAddressSkipsTheCountryLimit() {
	limits := usage.ChannelLimits{Countries: []string{"US"}}
	for _, row := range []struct {
		channel, to string
		refused     bool
	}{
		{Voice, "sips:queue@pbx.example.com", false},
		{SMS, "sip:queue@pbx.example.com", true},
		{WhatsApp, "sip:queue@pbx.example.com", true},
		{IMessage, "SIP:queue@pbx.example.com", true},
		{Voice, "+442079460000", true},
	} {
		err, code := (&Gate{}).overTier(s.T().Context(), "org", row.channel, row.to, Call{}, limits)
		if row.refused {
			s.Equal(codeCountry, code, "%s to %s", row.channel, row.to)
			s.Equal(codeCountry, RefusalCode(err), "%s to %s", row.channel, row.to)
			continue
		}
		s.NoError(err, "%s to %s", row.channel, row.to)
	}
}
