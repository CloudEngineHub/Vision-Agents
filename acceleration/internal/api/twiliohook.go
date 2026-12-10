package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/vendors"
)

// twilioCallHookPath is the voice URL a Twilio number is pointed at. Twilio asks it what to do
// with each call to the number.
const twilioCallHookPath = phone.TwilioCallHookPath

// twilioCallLimit caps the form Twilio posts, which is a few hundred bytes
// (https://www.twilio.com/docs/voice/twiml, "Twilio's request to your application").
const twilioCallLimit = 64 << 10

// twilioCallAnsweredFor is how long an answered CallSid is remembered, so how long a copy of a
// signed call is refused. Twilio's signature holds no time
// (https://www.twilio.com/docs/usage/webhooks/webhooks-security), so after it a copy is answered
// again. A week is far past any call: Twilio ends one after 4 hours, or 24 with its longer limit
// turned on (timeLimit, https://www.twilio.com/docs/voice/twiml/dial), and it bounds the keys to
// one week's calls.
const twilioCallAnsweredFor = 7 * 24 * time.Hour

// twilioCallSidLimit is the longest CallSid that is marked. A Call's Sid is 34 characters
// (^CA[0-9a-fA-F]{32}$, https://www.twilio.com/docs/voice/api/call-resource), so 64 bytes keeps
// every key small; a call with a longer one, or none, is hung up.
const twilioCallSidLimit = 64

// twilioPlans are the TwiML answers to a Twilio call.
var twilioPlans = callPlans{
	vendor: "twilio", brand: "Twilio", answeredFor: twilioCallAnsweredFor, sidLimit: twilioCallSidLimit,
	renderDial:   vendors.TwilioCallAnswers.Dial,
	renderReject: vendors.TwilioCallAnswers.Reject, renderHangup: vendors.TwilioCallAnswers.Hangup,
}

// receiveTwilioCall answers a call to one of the router's Twilio numbers with TwiML that dials
// that number's Stream trunk, its credentials in the answer's body.
//
// Once the request is known to be Twilio's, every failure is a hangup or a reject rather than an
// HTTP error, as for a Telnyx call: Twilio would otherwise play its own error to the caller.
//
// Each CallSid is answered once: a signed call has no time in it, so a copy of it would get the
// trunk's credentials again. Twilio sends a call again only when it got no answer: by default
// after a failed connect or TLS handshake, and with the URL's overrides after a read timeout or a
// 5xx (https://www.twilio.com/docs/usage/webhooks/webhooks-connection-overrides). So the CallSid
// is marked before the answer and forgotten when the answer did not reach Twilio, and a copy of a
// call whose answer did is hung up.
func (s *Server) receiveTwilioCall(w http.ResponseWriter, r *http.Request) {
	if !s.twilioConfigured() {
		// Without the token anyone could ask this path for a number's trunk credentials.
		writeError(w, notConfigured("twilio", "this deployment cannot receive Twilio calls"))
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, twilioCallLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, payloadTooLarge("the call is too large"))
		return
	}
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the call"))
		return
	}
	// Twilio signs the form, so one that cannot be read cannot be shown to be Twilio's.
	form, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, invalidRequest("the body is not a URL-encoded form"))
		return
	}
	if err := s.twilioSigned(r, twilioCallHookPath, form); err != nil {
		s.logger.Warn("refused a twilio call webhook", "reason", err.Error())
		writeError(w, unauthenticated("the call has no valid Twilio signature"))
		return
	}

	logger := s.logger.With("call_sid", form.Get("CallSid"))
	if s.twilioAccountSID == "" {
		// Otherwise a signed call that names no account would match.
		twilioPlans.hangUp(w, logger, "hung up a twilio call: TWILIO_ACCOUNT_SID is not set")
		return
	}
	// The token signs for one account, but a call naming another is not this router's to answer
	// even so: its numbers are bought and attached under TWILIO_ACCOUNT_SID.
	if account := form.Get("AccountSid"); account != s.twilioAccountSID {
		twilioPlans.hangUp(w, logger, "hung up a twilio call on another account than TWILIO_ACCOUNT_SID",
			"account_sid", account)
		return
	}
	if direction := form.Get("Direction"); direction != "inbound" {
		twilioPlans.hangUp(w, logger, "hung up a twilio call that is not inbound", "direction", direction)
		return
	}
	to := form.Get("To")
	if to == "" {
		twilioPlans.hangUp(w, logger, "hung up a twilio call that names no number")
		return
	}
	s.answerCallOnce(w, r, logger, twilioPlans, form.Get("CallSid"), to)
}
