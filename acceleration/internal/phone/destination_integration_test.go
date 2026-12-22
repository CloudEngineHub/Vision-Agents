//go:build integration

package phone

import (
	"time"

	"github.com/nyaruka/phonenumbers"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

// finnish is a number in a country the deployment's vendor accounts do not call.
const finnish = "+358401234567"

func (s *AppsSuite) TestACallToACountryTheVendorsDoNotCallIsRefusedBeforeTheVendorIsAsked() {
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: finnish,
	})

	s.ErrorIs(err, ErrDestinationRefused, "answered as call_refused")
	s.ErrorIs(err, ErrNotDialable, "a campaign ends the contact instead of trying it again")
	s.ErrorContains(err, `"FI"`)
	s.NotContains(err.Error(), finnish, "the message names no end user's number")
	s.Empty(s.vendor.dialed.To, "the vendor was not asked")
	s.Empty(s.deployment.Trunks(), "nothing was made at Stream")
}

func (s *AppsSuite) TestACallToANumberSharingTheUSDialCodeOutsideTheUSIsRefused() {
	// Jamaica dials +1 like the US, and a US vendor account does not call it.
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+18765551234",
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Empty(s.vendor.dialed.To)
}

func (s *AppsSuite) TestACallToTheUSOrCanadaStillReachesTheVendor() {
	for _, to := range []string{"+15125550123", "+14165550123"} {
		_, err := s.service.Call(s.ctx, CallRequest{
			Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: to,
		})
		s.Require().NoError(err, to)
		s.Equal(to, s.vendor.dialed.To)
	}
}

func (s *AppsSuite) TestATransferToACountryTheVendorsDoNotCallIsRefusedBeforeTheVendorIsAsked() {
	s.ownApp()

	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: finnish,
		CallID: "call-1", StreamApp: 4242,
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Empty(s.vendor.dialed.To)
	s.Empty(s.own.Trunks())
}

// transfersWithRing transfers a call with a ring time, and returns what the vendor was asked to dial.
func (s *AppsSuite) transfersWithRing(ring time.Duration) Outbound {
	s.ownApp()
	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+15125550123",
		CallID: "call-1", StreamApp: 4242, RingTimeout: ring,
	})
	s.Require().NoError(err)
	s.Require().Equal("+15125550123", s.vendor.dialed.To)
	return s.vendor.dialed
}

func (s *AppsSuite) TestATransferRingsForAsLongAsItIsAsked() {
	s.Equal(30*time.Second, s.transfersWithRing(30*time.Second).RingTimeout)
}

func (s *AppsSuite) TestATransferWithNoRingTimeKeepsTheVendorsDefault() {
	s.Zero(s.transfersWithRing(0).RingTimeout)
}

func (s *AppsSuite) TestATransferStillDialsOnAVendorThatCannotLimitTheRinging() {
	s.vendor.undialable = []CallFeature{FeatureRingTimeout}

	s.Zero(s.transfersWithRing(30 * time.Second).RingTimeout)
}

func (s *AppsSuite) TestACallThroughACustomersOwnTrunkReachesAnyCountry() {
	e164 := aNumber()
	trunk := s.onATrunk(s.customer, e164, StreamLegShared)

	_, err := trunk.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: e164, To: finnish,
	})

	s.Require().NoError(err, "the customer's own carrier decides where its trunk calls")
	s.Equal(finnish, trunk.vendor.dialed.To)
}

func (s *AppsSuite) TestATransferThroughACustomersOwnTrunkReachesAnyCountry() {
	s.ownApp()
	e164 := aNumber()
	trunk := s.onATrunk(s.customer, e164, StreamLegShared)

	_, err := trunk.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: e164, To: finnish,
		CallID: "call-1", StreamApp: 4242,
	})

	s.Require().NoError(err)
	s.Equal(finnish, trunk.vendor.dialed.To)
}

func (s *AppsSuite) TestARefusedCallAsksStreamNothing() {
	before := len(s.deployment.Requests(s.deployment.Key))

	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: finnish,
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Len(s.deployment.Requests(s.deployment.Key), before, "nothing was asked of Stream")
}

func (s *AppsSuite) TestARefusedTransferAsksStreamNothing() {
	s.ownApp()
	before := len(s.own.Requests(s.own.Key))

	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: finnish,
		CallID: "call-1", StreamApp: 4242,
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Len(s.own.Requests(s.own.Key), before, "nothing was asked of Stream")
}

func (s *AppsSuite) TestACallToACallingCodeOfNoCountryIsRefused() {
	// +882 is an international network. It belongs to no country.
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+882345678901",
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.ErrorIs(err, ErrNotDialable)
	s.Empty(s.vendor.dialed.To)
}

func (s *AppsSuite) TestATransferToACallingCodeOfNoCountryIsRefused() {
	s.ownApp()

	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+882345678901",
		CallID: "call-1", StreamApp: 4242,
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Empty(s.vendor.dialed.To)
	s.Empty(s.own.Trunks())
}

func (s *AppsSuite) TestACallToANumberNoCountryOfASharedCallingCodeHoldsIsRefused() {
	// The UK, Guernsey, Jersey and the Isle of Man share +44. This number is too short for each.
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+4420718387",
	})

	s.ErrorIs(err, ErrDestinationRefused)
	s.Empty(s.vendor.dialed.To)
}

// A country added to calledIn fails this test, so each change to the list is made on purpose.
func (s *AppsSuite) TestOnlyTheUSAndCanadaAreCalled() {
	for region := range phonenumbers.GetSupportedRegions() {
		example := phonenumbers.GetExampleNumber(region)
		if example == nil {
			continue
		}
		to := phonenumbers.Format(example, phonenumbers.E164)
		_, err := s.service.Call(s.ctx, CallRequest{
			Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: to,
		})
		if region == "US" || region == "CA" {
			s.NoError(err, region)
			continue
		}
		s.ErrorIs(err, ErrDestinationRefused, region)
	}
}

func (s *AppsSuite) TestACallToAUSAreaCodeThePhoneLibraryDoesNotKnowReachesTheVendor() {
	_, err := s.service.Call(s.ctx, CallRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "+12005550123",
	})

	s.Require().NoError(err)
	s.Equal("+12005550123", s.vendor.dialed.To)
}

func (s *AppsSuite) TestATransferToASipAddressSkipsTheCountriesAndReachesTheVendor() {
	s.ownApp()

	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "sips:queue@pbx.example.com",
		CallID: "call-1", StreamApp: 4242,
	})

	s.Require().NoError(err, "a SIP address has no country to refuse")
	s.Equal("sips:queue@pbx.example.com", s.vendor.dialed.To)
}

func (s *AppsSuite) TestATransferToASipAddressThroughACustomersOwnTrunkIsRefusedBeforeAnythingIsMade() {
	s.ownApp()
	e164 := aNumber()
	trunk := s.onATrunk(s.customer, e164, StreamLegShared)
	before := len(s.own.Requests(s.own.Key))

	_, err := trunk.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: e164, To: "sip:queue@pbx.example.com",
		CallID: "call-1", StreamApp: 4242,
	})

	s.ErrorIs(err, ErrInvalid)
	s.ErrorContains(err, `"sip_trunk"`)
	s.Empty(trunk.vendor.dialed.To, "the router sent no INVITE to the host")
	s.Len(s.own.Requests(s.own.Key), before, "nothing was asked of Stream")
}

func (s *AppsSuite) TestATransferToASipAddressOnAnIPAddressIsRefused() {
	s.ownApp()

	_, err := s.service.Transfer(s.ctx, TransferRequest{
		Owner: routing.Owner{CustomerID: s.customer}, From: s.e164, To: "sip:queue@10.0.0.5",
		CallID: "call-1", StreamApp: 4242,
	})

	s.ErrorIs(err, ErrInvalid)
	s.Empty(s.vendor.dialed.To)
}

func (s *AppsSuite) TestOnlyTelnyxAndTwilioNumbersTransferToASipAddress() {
	s.ownApp()
	for vendor, dials := range map[string]bool{"telnyx": true, "twilio": true, "plivo": false, "vonage": false} {
		s.Run(vendor, func() {
			number := &stub{vendor: vendor, leg: StreamLegShared}
			registry := NewRegistry(s.config())
			registry.Register(vendor, func() (Provider, error) { return number, nil })
			for _, name := range s.credentials(vendor) {
				s.T().Setenv(name, "set")
			}
			service, err := NewService(ServiceOptions{Registry: registry, Store: s.store, Apps: s.apps, PublicURL: "https://router.example"})
			s.Require().NoError(err)
			e164 := aNumber()
			s.Require().NoError(s.store.PhoneNumbers.Insert(s.ctx, &store.PhoneNumber{
				E164: e164, Vendor: vendor, Country: "US", CustomerID: s.customer, PurchasedAt: time.Now().UTC(),
			}))

			_, err = service.Transfer(s.ctx, TransferRequest{
				Owner: routing.Owner{CustomerID: s.customer}, From: e164, To: "sips:queue@pbx.example.com",
				CallID: "call-1", StreamApp: 4242,
			})

			if dials {
				s.Require().NoError(err)
				s.Equal("sips:queue@pbx.example.com", number.dialed.To)
				return
			}
			s.ErrorIs(err, ErrInvalid)
			s.Empty(number.dialed.To, "nothing is dialled from a number on another vendor")
		})
	}
}
