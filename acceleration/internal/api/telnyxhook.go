package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/routes"
	phonetelnyx "github.com/GetStream/Vision-Agents/acceleration/internal/phone/telnyx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/telnyxsig"
)

// telnyxCallHookPath is the voice URL of the Telnyx TeXML application every attached
// Telnyx number is on. Telnyx asks it what to do with each call to one of them.
const telnyxCallHookPath = routes.Version + routes.TelnyxCallHookPath

// telnyxCallAnsweredFor is how long an answered CallSid is remembered, and so how long a copy of a
// signed call is refused. Telnyx signs the time, and the router accepts a request up to
// telnyxsig.Tolerance (5 minutes) before or after it, so a copy can arrive up to 10 minutes after
// the first answer. The extra minute is margin: the key is timed from the mark, which comes after the check.
const telnyxCallAnsweredFor = 2*telnyxsig.Tolerance + time.Minute

// telnyxCallSidLimit is the longest CallSid that is marked. Telnyx documents no length for it, so
// the limit is generous and only keeps every key small; a call with a longer one, or none, is hung up.
const telnyxCallSidLimit = 256

// telnyxPlans are the TeXML answers to a Telnyx call.
var telnyxPlans = callPlans{
	vendor: "telnyx", brand: "Telnyx", answeredFor: telnyxCallAnsweredFor, sidLimit: telnyxCallSidLimit,
	renderDial:   phonetelnyx.RenderInbound,
	renderReject: phonetelnyx.RenderReject, renderHangup: phonetelnyx.RenderHangup,
}

// telnyxCallLimit caps the form Telnyx posts, which is a few hundred bytes.
const telnyxCallLimit = 64 << 10

// receiveTelnyxCall answers a call to one of the numbers on the TeXML application with
// TeXML that dials that number's Stream trunk.
//
// Once the request is known to be Telnyx's, every failure is a hangup rather than an HTTP
// error: Telnyx would otherwise play its own error to the caller, and a hangup is also
// what stops one number's call from ever being sent anywhere but its own trunk.
//
// Each CallSid is answered once. A signed call is accepted up to telnyxsig.Tolerance either side of its
// timestamp, so a copy of it would get the trunk's credentials again. Telnyx's docs do not say when it
// sends a call again, only that it uses the application's fallback URL when the voice URL gives an error
// response (https://support.telnyx.com/en/articles/4374050-configuring-call-control-texml-applications-voice-api).
// So the CallSid is marked before the answer. It is forgotten when the router sees the answer fail,
// or Telnyx ends the request first, as for a Twilio call, and a copy of it is then answered. An answer
// that was written and then lost is not seen, so its copy is hung up.
func (s *Server) receiveTelnyxCall(w http.ResponseWriter, r *http.Request) {
	if s.telnyxPublicKey == nil {
		// Without the key anyone could ask this path for a number's trunk credentials.
		writeError(w, notConfigured("telnyx", "this deployment cannot receive Telnyx calls"))
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, telnyxCallLimit))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, payloadTooLarge("the call is too large"))
		return
	}
	if err != nil {
		writeError(w, invalidRequest("the router cannot read the call"))
		return
	}
	err = telnyxsig.Verify(s.telnyxPublicKey,
		r.Header.Get(telnyxsig.TimestampHeader), r.Header.Get(telnyxsig.SignatureHeader), body, time.Now())
	if err != nil {
		s.logger.Warn("refused a telnyx call webhook", "reason", err.Error())
		writeError(w, unauthenticated("the call has no valid Telnyx signature"))
		return
	}

	form, err := url.ParseQuery(string(body))
	if err != nil {
		telnyxPlans.hangUp(w, s.logger, "hung up a telnyx call whose form could not be read")
		return
	}
	logger := s.logger.With("call_sid", form.Get("CallSid"))
	if direction := form.Get("Direction"); direction != "inbound" {
		telnyxPlans.hangUp(w, logger, "hung up a telnyx call that is not inbound", "direction", direction)
		return
	}
	if s.telnyxConnectionID == "" {
		// Otherwise a signed call that names no application would match.
		telnyxPlans.hangUp(w, logger, "hung up a telnyx call: TELNYX_CONNECTION_ID is not set")
		return
	}
	// Dev and hosted routers share one Telnyx account, so a call for the other router's
	// application is signed with the same key. Its numbers are not in this database, but the
	// check keeps that from being the only thing that stops it.
	if connection := form.Get("ConnectionId"); connection != s.telnyxConnectionID {
		telnyxPlans.hangUp(w, logger, "hung up a telnyx call on another TeXML application than TELNYX_CONNECTION_ID",
			"connection_id", connection)
		return
	}
	to := form.Get("To")
	if to == "" {
		telnyxPlans.hangUp(w, logger, "hung up a telnyx call that names no number")
		return
	}
	s.answerCallOnce(w, r, logger, telnyxPlans, form.Get("CallSid"), to)
}
