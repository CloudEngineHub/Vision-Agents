//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"
)

// SIPTrunksSuite covers customers' own SIP trunks over HTTP. Every test makes its own app,
// so nothing one test adds is in another's way.
type SIPTrunksSuite struct {
	RouterSuite
}

func TestSIPTrunksSuite(t *testing.T) {
	runSuite(t, new(SIPTrunksSuite))
}

func (s *SIPTrunksSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

// e164 is a fictional number of this run's own, since nothing is cleaned up between runs.
func e164() string {
	return fmt.Sprintf("+1555%07d", rand.IntN(10_000_000))
}

func (s *SIPTrunksSuite) createTrunk() SipTrunk {
	var created SipTrunk
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/phone/trunks",
		map[string]any{
			"name": "main", "host": "trunk.example.com", "username": "agent",
			"password": "s3cret", "late_offer": true,
		}, &created))
	return created
}

func (s *SIPTrunksSuite) TestATrunkIsCreatedWithDefaultsAndNoPasswordInTheAnswer() {
	status, payload := s.serverClient.call(http.MethodPost, "/v1/phone/trunks", map[string]any{
		"name": "main", "host": "trunk.example.com", "username": "agent", "password": "s3cret",
	})
	s.Require().Equal(http.StatusCreated, status, string(payload))
	s.NotContains(string(payload), "s3cret")
	s.NotContains(string(payload), "password_sealed")

	created := s.createTrunk()
	s.Equal(5060, created.Port)
	s.Equal("tcp", created.Transport)
	s.Equal([]string{"PCMU", "PCMA"}, created.Codecs)
	s.True(created.HasPassword)
}

func (s *SIPTrunksSuite) TestATrunkNeedsAPassword() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/phone/trunks", map[string]any{
		"name": "main", "host": "trunk.example.com", "username": "agent",
	})
	s.Equal(http.StatusBadRequest, status)
	s.Equal("password must not be empty", failure)
}

func (s *SIPTrunksSuite) TestEveryProblemWithATrunkIsNamedAtOnce() {
	status, failure := s.serverClient.failure(http.MethodPost, "/v1/phone/trunks", map[string]any{
		"name": "main", "host": "sip:trunk.example.com", "username": "agent", "password": "s3cret",
		"transport": "sctp", "codecs": []string{"OPUS"},
	})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(`host must not contain ":", "@", "/", ";" or a space; `+
		`transport must be "udp", "tcp" or "tls"; the codec "OPUS" is not available: use "PCMU", "PCMA" or "G722"`, failure)
}

func (s *SIPTrunksSuite) TestATrunkWithoutAHostIsRefusedAtHost() {
	status, failure := s.serverClient.failureDetail(http.MethodPost, "/v1/phone/trunks", map[string]any{
		"name": "main", "username": "agent", "password": "s3cret",
	})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(map[string]string{"host": "host must not be empty"}, failure.ExceptionFields)
}
func (s *SIPTrunksSuite) TestABadNumberIsRefusedWithItsReason() {
	created := s.createTrunk()

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/phone/trunks/"+created.Id+"/numbers",
		map[string]any{"e164": "5550000", "country": "USA"})
	s.Equal(http.StatusBadRequest, status)
	s.Equal(`e164 must be a phone number in E.164 format, for example +15551234567; `+
		`country must be a code of two letters, for example "US"`, failure)
}

func (s *SIPTrunksSuite) TestUpdatingWithoutAPasswordKeepsIt() {
	created := s.createTrunk()

	var updated SipTrunk
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/phone/trunks/"+created.Id,
		map[string]any{"name": "renamed", "port": 5080}, &updated))
	s.Equal("renamed", updated.Name)
	s.Equal(5080, updated.Port)
	s.Equal("trunk.example.com", updated.Host)
	s.True(updated.HasPassword)
}

func (s *SIPTrunksSuite) TestAPasswordSealedAtNoKeyIsNotAPassword() {
	created := s.createTrunk()
	// What a data move leaves on a trunk whose password was set again before it.
	_, err := s.store.GlobalDB().ExecContext(context.Background(),
		"UPDATE sip_trunks SET password_kek_version = 0 WHERE id = ?", created.Id)
	s.Require().NoError(err)

	var got SipTrunk
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/phone/trunks/"+created.Id, nil, &got))
	s.False(got.HasPassword)
}

func (s *SIPTrunksSuite) TestAnEmptyPasswordIsRefused() {
	created := s.createTrunk()

	status, failure := s.serverClient.failure(http.MethodPatch, "/v1/phone/trunks/"+created.Id,
		map[string]any{"password": ""})
	s.Equal(http.StatusBadRequest, status)
	s.Equal("password must not be empty", failure)
}

func (s *SIPTrunksSuite) TestAnotherCustomersTrunkIsNotFound() {
	created := s.createTrunk()
	s.useApp(s.data.createApp())

	for _, request := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/phone/trunks/" + created.Id, nil},
		{http.MethodPatch, "/v1/phone/trunks/" + created.Id, map[string]any{"name": "mine"}},
		{http.MethodDelete, "/v1/phone/trunks/" + created.Id, nil},
		{http.MethodPost, "/v1/phone/trunks/" + created.Id + "/numbers", map[string]any{"e164": e164(), "country": "US"}},
	} {
		status, failure := s.serverClient.failure(request.method, request.path, request.body)
		s.Equal(http.StatusNotFound, status, request.method+" "+request.path)
		s.Equal(`the SIP trunk with ID "`+created.Id+`" does not exist`, failure, request.method+" "+request.path)

		// The same answer as for an id nobody made, so a trunk id says nothing about whose it is.
		neverStatus, neverFailure := s.serverClient.failure(request.method,
			strings.Replace(request.path, created.Id, "never-made", 1), request.body)
		s.Equal(neverStatus, status, request.method+" "+request.path)
		s.Equal(neverFailure, strings.Replace(failure, created.Id, "never-made", 1), request.method+" "+request.path)
	}

	var listed []SipTrunk
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/phone/trunks", nil, &listed))
	s.Empty(listed)
}

func (s *SIPTrunksSuite) TestANumberOnATrunkIsListedWithItsTrunk() {
	created := s.createTrunk()
	number := e164()

	var added PhoneNumber
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/phone/trunks/"+created.Id+"/numbers", map[string]any{"e164": number, "country": "us"}, &added))
	s.Equal("sip_trunk", added.Vendor)
	s.Equal("US", added.Country)
	s.Equal(int64(0), added.MonthlyCostMicros)
	s.Require().NotNil(added.SipTrunkId)
	s.Equal(created.Id, *added.SipTrunkId)

	var numbers []PhoneNumber
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/phone/numbers", nil, &numbers))
	s.Require().Len(numbers, 1)
	// Postgres keeps microseconds, the answer to the POST had nanoseconds.
	s.WithinDuration(added.PurchasedAt, numbers[0].PurchasedAt, time.Millisecond)
	numbers[0].PurchasedAt = added.PurchasedAt
	s.Equal(added, numbers[0])
}

func (s *SIPTrunksSuite) TestATrunkWithANumberCannotBeDeletedUntilItIsReleased() {
	created := s.createTrunk()
	number := e164()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/phone/trunks/"+created.Id+"/numbers", map[string]any{"e164": number, "country": "US"}, nil))

	status, failure := s.serverClient.failure(http.MethodDelete, "/v1/phone/trunks/"+created.Id, nil)
	s.Equal(http.StatusConflict, status)
	s.Equal(`the SIP trunk with ID "`+created.Id+`" has phone numbers: release them first`, failure)

	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/phone/numbers/"+number, nil, nil))
	s.Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/phone/trunks/"+created.Id, nil, nil))
}

func (s *SIPTrunksSuite) TestTheSameNumberTwiceIsAConflict() {
	created := s.createTrunk()
	number := e164()
	path := "/v1/phone/trunks/" + created.Id + "/numbers"
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, path,
		map[string]any{"e164": number, "country": "US"}, nil))

	status, failure := s.serverClient.failure(http.MethodPost, path, map[string]any{"e164": number, "country": "US"})
	s.Equal(http.StatusConflict, status)
	s.Equal("the phone number is already one of your numbers", failure)
}

func (s *SIPTrunksSuite) TestANumberAnotherAppHoldsIsAConflictThatNamesNoApp() {
	theirs := s.createTrunk()
	number := e164()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/phone/trunks/"+theirs.Id+"/numbers", map[string]any{"e164": number, "country": "US"}, nil))
	holder := s.app
	s.useApp(s.data.createApp())
	ours := s.createTrunk()

	status, payload := s.serverClient.call(http.MethodPost, "/v1/phone/trunks/"+ours.Id+"/numbers",
		map[string]any{"e164": number, "country": "US"})

	s.Equal(http.StatusConflict, status, string(payload))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered))
	s.Equal(codePhoneNumberHeldElsewhere, answered.Error.Code)
	s.Equal(errNumberHeldElsewhere.Message, answered.Error.Message)
	for _, named := range []string{holder.app.ID, holder.app.Name, holder.organization.ID, theirs.Id} {
		s.NotContains(string(payload), named)
	}
	var numbers []PhoneNumber
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/phone/numbers", nil, &numbers))
	s.Empty(numbers)
}

func (s *SIPTrunksSuite) TestSIPTrunkIsNotAVendorOnOffer() {
	var vendors []PhoneVendor
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/phone/vendors", nil, &vendors))
	s.NotEmpty(vendors)
	for _, vendor := range vendors {
		s.NotEqual("sip_trunk", vendor.Vendor)
	}
}

func (s *SIPTrunksSuite) TestATrunkNumberCannotBeAttached() {
	created := s.createTrunk()
	number := e164()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost,
		"/v1/phone/trunks/"+created.Id+"/numbers", map[string]any{"e164": number, "country": "US"}, nil))

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/phone/numbers/"+number+"/attach", nil)
	s.Equal(http.StatusBadRequest, status)
	s.Equal("a phone number on your own SIP trunk cannot be attached", failure)
}

func (s *SIPTrunksSuite) TestNoTrunkAnswerCarriesThePassword() {
	created := s.createTrunk()

	for _, request := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/phone/trunks", nil},
		{http.MethodGet, "/v1/phone/trunks/" + created.Id, nil},
		{http.MethodPatch, "/v1/phone/trunks/" + created.Id, map[string]any{"password": "n3w-s3cret"}},
	} {
		status, payload := s.serverClient.call(request.method, request.path, request.body)
		s.Require().Equal(http.StatusOK, status, string(payload))
		for _, leak := range []string{"s3cret", "password_sealed", "PasswordSealed", "password_kek_version", "PasswordKEKVersion"} {
			s.NotContains(string(payload), leak, request.method+" "+request.path)
		}
		s.Contains(string(payload), `"has_password":true`, request.method+" "+request.path)
	}
}

func (s *SIPTrunksSuite) TestATrunkThatNeverExistedIsNotFound() {
	for _, request := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/v1/phone/trunks/never-made", nil},
		{http.MethodPatch, "/v1/phone/trunks/never-made", map[string]any{"name": "mine"}},
		{http.MethodDelete, "/v1/phone/trunks/never-made", nil},
		{http.MethodPost, "/v1/phone/trunks/never-made/numbers", map[string]any{"e164": e164(), "country": "US"}},
	} {
		status, failure := s.serverClient.failure(request.method, request.path, request.body)
		s.Equal(http.StatusNotFound, status, request.method+" "+request.path)
		s.Equal(`the SIP trunk with ID "never-made" does not exist`, failure, request.method+" "+request.path)
	}
}
