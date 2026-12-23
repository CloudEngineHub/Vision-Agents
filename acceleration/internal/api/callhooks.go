package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	getstream "github.com/GetStream/getstream-go/v5"

	"github.com/GetStream/Vision-Agents/acceleration/internal/activity"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/omnichannel"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// signatureHeader carries the HMAC Stream signs a delivery with.
const signatureHeader = "X-Signature"

// errUnreadableCallEvent is the error for a call event that has no type or has a body that the
// router cannot parse.
var errUnreadableCallEvent = invalidRequest("the router cannot read the call event")

// callEvent is the part of a call event this hook acts on.
//
// The SDK's own event structs are not used to decode, only to verify: its Timestamp reads
// epoch nanoseconds and writes RFC 3339, so a delivery carrying one format fails to parse
// as the other and would be refused as though it were unsigned. The one timestamp read,
// created_at, is read here in either format (eventTime), and the rest are a few strings.
type callEvent struct {
	CallCid string `json:"call_cid"`
	// SessionID is Stream's own session of the call, which its call stats are kept under.
	SessionID string `json:"session_id"`
	// CreatedAt is when Stream made the event (eventTime), which a call's legs are timed by:
	// a delivery can be late, or come before one made earlier.
	CreatedAt json.RawMessage `json:"created_at"`
	Call      struct {
		// Custom is whatever was put on the Stream call. Stream takes arbitrary JSON here.
		Custom map[string]any `json:"custom"`
		// Session lists who is in the call, which is where the caller's number is.
		Session *struct {
			Participants []callParticipant `json:"participants"`
		} `json:"session"`
	} `json:"call"`
	// Participant is who joined or left, on a participant event.
	Participant *callParticipant `json:"participant"`
}

// callParticipant is somebody in a call: a phone is a user named sip-<number>, and its user
// session is what names it on the event saying it left.
type callParticipant struct {
	UserSessionID string `json:"user_session_id"`
	User          struct {
		ID string `json:"id"`
	} `json:"user"`
}

// phone reports whether the participant is a phone, on a call over SIP.
func (p callParticipant) phone() bool {
	_, ok := phone.CallerNumber(p.User.ID)
	return ok
}

// receiveCallEvent takes the call events Stream sends and turns an arriving phone call into
// a call a worker is asked to answer.
//
// This is what makes inbound calling possible at all: a caller reaches a Stream call by
// themselves, over SIP, and nothing here knows about it until this arrives. Like the vendor
// answer host it carries no customer header, because Stream is not a customer. It is
// authenticated by signature instead.
//
// Every outcome short of something that did not come from Stream is a 200. Stream retries a
// non-2xx, and none of the reasons this cannot place a call — no worker waiting, a call
// belonging to nobody — get better on a second delivery, while the caller is on the line for
// the whole of it. There are three exceptions, each answered 503. A phone's join or leave the
// database could not take: its minutes are lost unless Stream delivers it again. A call
// that arrived moments ago which a shard that did not answer may have placed
// (arrivingCallRetryFor): dispatching it could put a second agent on the call. And a call whose
// routing policy keeps it in a geography no shard of which took it (errResidencyDown).
func (s *Server) receiveCallEvent(w http.ResponseWriter, r *http.Request) {
	if !s.hooksConfigured() {
		// Refusing is the only safe answer: without the secret there is no way to tell
		// Stream from anyone who found the URL, and this path starts agents.
		writeError(w, notConfigured("call_events", "this deployment cannot take call events"))
		return
	}

	payload, ok := readHook(w, r, "call event")
	if !ok {
		s.logger.Warn("rejected a call event before reading its signature")
		return
	}
	origin, ok := s.verifyHook(w, r, payload, "call event")
	if !ok {
		return
	}
	s.noteHook(r.Context(), origin)
	r = loggedHook(r, origin)
	// What the event starts here, an ended call's episode summaries, no key started.
	r = r.WithContext(routing.WithAttribution(r.Context(), routing.Attribution{APIKey: routing.OriginHookVideo}))

	eventType := getstream.GetEventType(payload)
	if eventType == "" {
		writeError(w, errUnreadableCallEvent)
		return
	}

	switch eventType {
	case getstream.EventTypeCallSessionStarted:
		var event callEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			writeError(w, errUnreadableCallEvent)
			return
		}
		// A call this router placed, or one already answered, is the shard's that holds its
		// legs and lines.
		if s.handedHome(w, r, origin, event, payload) {
			return
		}
		if !s.dispatchArrivingCall(w, r, origin, event, payload) {
			return
		}

	case getstream.EventTypeCallSessionEnded:
		var event callEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			writeError(w, errUnreadableCallEvent)
			return
		}
		if s.handedHome(w, r, origin, event, payload) {
			return
		}
		// Asked before the release, which deletes what marks a placed call.
		ended, phoneCall := s.endedPhoneCall(r, origin, event)
		s.releaseEndedCall(r, origin, event)
		s.endCallEpisodes(r, origin, event)
		if phoneCall {
			s.logCallSites(r.Context(), ended)
		}

	case getstream.EventTypeCallSessionParticipantJoined, getstream.EventTypeCallSessionParticipantLeft:
		var event callEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			writeError(w, errUnreadableCallEvent)
			return
		}
		if s.handedHome(w, r, origin, event, payload) {
			return
		}
		if !s.phoneJoinedOrLeft(r, origin, eventType, event) {
			// Stream delivers it again, which a join or leave already recorded is nothing to.
			writeError(w, unavailable("the router could not record the call event: send it again"))
			return
		}

	default:
		s.logger.DebugContext(r.Context(), "ignoring a call event", "type", eventType)
	}
	w.WriteHeader(http.StatusOK)
}

// arrivingCallRetryFor is how long after Stream made a call.session_started a delivery whose
// call cannot yet be told apart from one the router placed is answered for Stream to deliver
// again. A caller left ringing rarely holds on past it, so a delivery later than that would
// put a worker on a call nobody is on. An event whose time cannot be read is not retried.
const arrivingCallRetryFor = 45 * time.Second

// dispatchArrivingCall works out whose call it is and hands it to one of their workers. A call
// it refuses is still answered 200, so the refusal's code is noted on w for the activity record.
// False is a call it could not yet tell what to do with, answered on w for Stream to deliver
// again.
func (s *Server) dispatchArrivingCall(w http.ResponseWriter, r *http.Request, origin hookOrigin, event callEvent, payload []byte) bool {
	callType, callID, split := strings.Cut(event.CallCid, ":")
	if !split {
		s.logger.Debug("a call event named no call", "cid", event.CallCid)
		return true
	}
	if s.store == nil {
		return true
	}

	// A call the router placed has its own worker already. Its leg comes in through the
	// number's routing rule, which names the number too, so it would look like a call to dial.
	placed, err := s.store.CallResources.Select(r.Context(), origin.scope(), callType, callID)
	if err != nil {
		// The router may have placed it, and dispatching it would put a second agent on it.
		// While the caller may still be ringing, Stream is told to deliver it again, and nothing
		// has been acted on yet. Past that, a delivery that lands once the shard is back would
		// send a worker to a call its caller has left, so it is dropped as before.
		if at := eventTime(event.CreatedAt); !at.IsZero() && time.Since(at) <= arrivingCallRetryFor {
			s.logger.Warn("could not tell whether the router placed a call, asking for it again", "cid", event.CallCid, "error", err)
			writeError(w, unavailable("the router cannot check now if it placed the call: send the event again"))
			return false
		}
		s.logger.Error("dropped an arriving call: could not tell whether the router placed it", "cid", event.CallCid, "error", err)
		return true
	}
	if len(placed) > 0 {
		s.logger.Debug("not dispatching a call the router placed", "cid", event.CallCid)
		return true
	}

	// Only a call one of the numbers reaches is a phone call. Every video call in the app
	// arrives here too, and there is nothing to answer on those.
	// And only a number attached in the app the hook came from: a call of the same name in
	// another app rings somebody else's phone.
	// A number attached today names each caller's call for the session answering it and
	// puts itself on the call; one attached before that names a call of its own.
	custom := extractCustomFields(event.Call.Custom)
	rung, fresh := custom[phone.NumberKey]
	var number store.PhoneNumber
	detached := false
	if fresh {
		// In deployment mode, any call in the shared Stream app can set custom.phone_number.
		// Require an actual SIP phone participant before routing by custom.phone_number so a
		// regular video call cannot hijack another tenant's number, agent, or billing.
		if extractPhoneCaller(event).number == "" {
			s.logger.Warn("ignored an arriving call claiming a phone number without a SIP phone participant",
				"call", event.CallCid, "stream_app", origin.app)
			return true
		}
		number, err = s.store.NumberRungInApp(r.Context(), origin.scope(), rung)
		if err != nil {
			if held, lookup := s.store.DetachedOwnTrunkNumberInApp(r.Context(), origin.scope(), rung); lookup == nil {
				number, err, detached = held, nil, true
			}
		}
	} else {
		number, err = s.store.NumberByCallInApp(r.Context(), origin.scope(), callType, callID)
	}
	if err == nil && !origin.deployment && number.CustomerID != origin.customer {
		err = store.ErrAmbiguousHook
	}
	if err == nil && !s.mayWrite(r.Context(), origin, number.CustomerID) {
		err = streamapp.ErrReadOnly
	}
	if err != nil {
		// Every call in the app arrives here: one no number reaches that is not named for a
		// number (store.ErrNoNumber) is a video call rather than a caller stuck. A call that
		// carries a number fails NumberRungInApp with another error, so it warns.
		level := slog.LevelWarn
		if errors.Is(err, store.ErrNoNumber) {
			level = slog.LevelDebug
		}
		attributes := []any{"call", event.CallCid, "stream_app", origin.app, "error", err}
		// Only a hook from the deployment's app finds a customer who may no longer write there
		// (mayWrite), so the line names that customer, whose caller is stuck, rather than the
		// deployment's app.
		if errors.Is(err, streamapp.ErrReadOnly) {
			attributes = append(attributes, "app_id", number.CustomerID)
		}
		s.logger.Log(r.Context(), level, "no number reaches an arriving call", attributes...)
		return true
	}
	// A detach keeps the line of a number on the customer's own trunk for its calls out, so the
	// carrier can still send calls to it. End such a call, because no agent answers it.
	if detached {
		noteRefusal(w, errNumberNotAttached.Code)
		s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID,
			"refused an arriving call to a number on the customer's own trunk that is not attached",
			"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164)
		return true
	}
	// In deployment mode the number is what says whose call it is.
	activity.NoteCustomer(r.Context(), number.CustomerID, activity.AreaHooksIn)
	country := cmp.Or(number.Country, phone.Country(number.E164))
	// The call is answered in the shard of the number's country, or the one its routing policy
	// places it in, so every delivery for it goes there. Recorded as delivered first, as a hook
	// carried to a worker's node is: the node it reaches does not record it again. One no shard
	// of its geography took is forgotten, so Stream's next delivery is placed.
	place, failure, refused := s.placed(r.Context(), number.CustomerID, number.ConfigID, s.shards.ForCountry(country))
	if refused {
		writeError(w, failure)
		return false
	}
	acted := false
	if len(place.shards) > 0 {
		if !s.acting(r.Context(), origin, getstream.EventTypeCallSessionStarted, payload) {
			return true
		}
		acted = true
		elsewhere, _, down := s.handedToShard(r.Context(), s.replayed(r, payload), place, shardWorkCall)
		if down {
			s.unrecord(r.Context(), origin, getstream.EventTypeCallSessionStarted, payload)
			writeError(w, errResidencyDown)
			return false
		}
		if elsewhere {
			return true
		}
	}
	// The caller is on the line from here, whether an agent answers or the call is refused
	// and ended below, and the vendor bills every second of it. No key placed it, so its
	// minutes are the app's, and priced by the country of the number rung. One leg per Stream
	// session, however often or late this is delivered; a delivery another node handed over
	// was opened there, unless it was handed to this node's shard before it was opened.
	if s.phone != nil && (!node.Forwarded(r.Context()) || node.HandedToShard(r.Context())) {
		caller := extractPhoneCaller(event)
		s.phone.OpenLeg(r.Context(), routing.Owner{
			CustomerID:  number.CustomerID,
			Attribution: routing.Attribution{APIKey: routing.OriginPhoneInbound},
			Tags:        number.Tags,
		}, store.CallLeg{
			StreamAppPK: number.StreamAppPK, CallType: callType, CallID: callID,
			StreamSessionID: event.SessionID, ParticipantSession: caller.UserSessionID, Vendor: number.Vendor,
			Direction: store.Inbound, LocalNumber: number.E164, RemoteNumber: caller.number,
			Country:  country,
			DialedAt: eventTime(event.CreatedAt),
		}, true)
	}
	// A suspension that cannot be read refuses the call too: it is there to stop fraud that
	// costs money.
	if _, err := s.store.TelephonySuspensions.Get(r.Context(), number.CustomerID); !errors.Is(err, store.ErrNotSuspended) {
		noteRefusal(w, codeTelephonySuspended)
		s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID, "refused an arriving call to a suspended app",
			"call", event.CallCid, "app_id", number.CustomerID, "error", err)
		return true
	}
	// The vendor bills the minutes of a call an agent answers, and the agent is billed work,
	// so an organization that may not pay has nobody answer.
	if err := s.gate.Admit(r.Context(), number.CustomerID); err != nil {
		code := refusedCallCode(err)
		noteRefusal(w, code)
		s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID, "refused an arriving call to an organization that may not pay for it",
			"call", event.CallCid, "app_id", number.CustomerID, "code", code)
		return true
	}
	// Only a call that rings a number is worth recording as delivered: every video call in
	// the app arrives here too.
	if !acted && !s.acting(r.Context(), origin, getstream.EventTypeCallSessionStarted, payload) {
		return true
	}
	// A number with an agent never goes to a worker, even one waiting: the router answers
	// it on this node.
	if number.ConfigID != "" {
		if s.sessions == nil {
			noteRefusal(w, errNoSessions.Code)
			s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID, "refused an arriving call to a number with an agent on a router that runs no sessions",
				"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164, "config", number.ConfigID)
			return true
		}
		// The agent joins before it is answering, which can outlast Stream's wait for the
		// hook: answered late, Stream delivers again while the agent joins.
		go s.answerWithAgent(context.WithoutCancel(r.Context()), s.sessions, origin, event, number, callType, callID)
		return true
	}
	// Nobody would answer it: refused like the number with an agent on a router with no
	// sessions, so it is ended and counted failed rather than left ringing.
	if s.dispatch == nil {
		noteRefusal(w, codeNotConfigured)
		s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID, "refused an arriving call to a number with no agent on a router that runs no dispatch",
			"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164)
		return true
	}
	if elsewhere, _ := s.forwardedToWorkers(r.Context(), s.replayed(r, payload), number.CustomerID, dispatch.Calls); elsewhere {
		return true
	}

	call := dispatch.Call{
		CallID:       callID,
		CallType:     callType,
		CalledNumber: number.E164,
		CallerNumber: extractCallEventCaller(event),
		Custom:       custom,
		At:           time.Now().UTC(),
	}
	if fresh {
		call.SessionID = callID
	}

	worker, err := s.dispatch.Assign(number.CustomerID, call)
	if err != nil {
		// Somebody is listening to a ringing phone that nothing is going to answer, which
		// is the most useful error this service can report.
		s.logger.Error("nobody could answer an arriving call",
			"call", event.CallCid, "session_id", event.SessionID, "app_id", number.CustomerID,
			"number", number.E164, "error", err)
		noteRefusal(w, unavailable("").Code)
		s.refuseArrivingCall(r.Context(), number, callType, callID, event.SessionID, "refused an arriving call no worker could take",
			"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164)
		return true
	}
	s.pinHook(origin, number.CustomerID, event.CallCid)
	s.logger.Info("handed an arriving call to a worker",
		"call", event.CallCid, "session_id", event.SessionID, "app_id", number.CustomerID,
		"number", number.E164, "caller", call.CallerNumber, "worker", worker.ID)
	arrived := []any{"worker", worker.ID, "stream_sip_host", phone.BridgeHost(number.BridgeURI)}
	if call.SessionID != "" {
		arrived = append(arrived, "session_id", call.SessionID)
	}
	s.logger.Info("arriving call sites", arrived...)
	return true
}

// answerWithAgent opens a session of the number's agent on the arriving call. It ends on its
// own once the caller hangs up, as any phone session does (Session.observe).
func (s *Server) answerWithAgent(ctx context.Context, sessions *session.Manager, origin hookOrigin, event callEvent, number store.PhoneNumber, callType, callID string) {
	config, err := s.store.AgentConfigs.Get(ctx, number.CustomerID, number.ConfigID)
	if err != nil {
		s.countLateRefusal(number.CustomerID, refusedCallCode(unknownOr(err, store.ErrNoAgentConfig, errUnknownConfig)))
		s.refuseArrivingCall(ctx, number, callType, callID, event.SessionID, "refused an arriving call to a number whose agent is gone",
			"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164,
			"config", number.ConfigID, "error", err)
		return
	}
	spec := session.FromConfig(config)
	// The number names each caller's call for the session answering it, as dispatch does.
	spec.ID, spec.MintedID = callID, true
	spec.CallType, spec.CallID = callType, callID
	spec.Text = false
	spec.PersistConversation = true
	// No user: a caller id is easy to fake, and as a user it would hand one caller the
	// agent's memory of another.
	spec.Phone = &session.PhoneSpec{Number: number.E164}
	spec.Attribution = routing.Attribution{APIKey: routing.OriginPhoneInbound}
	// The number's tags over the config's, as a campaign's over its config's.
	tags := routing.Tags{}
	maps.Copy(tags, spec.Tags)
	maps.Copy(tags, number.Tags)
	spec.Tags = tags
	// Before Create: the manager picks the Stream app the agent joins in from this pin.
	s.pinHook(origin, number.CustomerID, event.CallCid)
	spec.Origin = session.OriginRouter
	created, err := sessions.Create(ctx, spec)
	if errors.Is(err, session.ErrSessionExists) {
		// Delivered again: deployment mode acts on every delivery. Refusing would hang up
		// on the agent already answering.
		s.logger.Debug("an arriving call is already answered", "call", event.CallCid, "number", number.E164)
		return
	}
	if err != nil {
		// A delivery that came while the first one's agent was joining fails to open the
		// conversation that agent has; refusing would hang up on it.
		if _, live := sessions.Get(callID, session.OwnerOf(spec)); live {
			s.logger.Debug("an arriving call is already answered", "call", event.CallCid, "number", number.E164, "error", err)
			return
		}
		s.logger.Error("nobody could answer an arriving call",
			"call", event.CallCid, "app_id", number.CustomerID,
			"number", number.E164, "config", number.ConfigID, "error", err)
		s.countLateRefusal(number.CustomerID, refusedCallCode(err))
		s.refuseArrivingCall(ctx, number, callType, callID, event.SessionID, "refused an arriving call its agent could not answer",
			"call", event.CallCid, "app_id", number.CustomerID, "number", number.E164, "config", number.ConfigID)
		return
	}
	s.logger.Info("an agent answered an arriving call",
		"call", event.CallCid, "app_id", number.CustomerID,
		"number", number.E164, "config", number.ConfigID, "session", created.ID())
}

// countLateRefusal counts a refusal of an arriving call made after Stream was answered 200, on
// the hook already counted for the number's app: the agent joins only after the answer, so the
// refusal cannot be noted on the response, and the call stays one request. Stream names no
// client, so the refusal goes in the API's row, as the hook did (recordActivity).
func (s *Server) countLateRefusal(appID, code string) {
	s.activity.RecordRefusal(activity.Request{
		AppID: appID, Area: activity.AreaHooksIn, Client: store.AuditSourceAPI, At: time.Now(), Refused: true, Code: code,
	})
}

// refusedCallCode is the code an arriving call refused for err is counted under. It is the code
// a session request refused for the same error is answered with, so a failure of our own, such
// as a database that did not answer, counts as an internal error rather than with no code.
func refusedCallCode(err error) string {
	if failure, ok := apierr.Of(refusedRequest(err)); ok {
		return failure.Code
	}
	return internalError().Code
}

// releaseEndedCall tears down the per-call SIP trunks a placed call or transfer created,
// now that the call is over. Everything short of a malformed event is a 200: Stream
// retries a non-2xx, and nothing here is worth a redelivery: the caller is not waiting on
// it, and cleanup is best-effort. ReleaseCall removes the record before deleting at Stream,
// so a failed Stream delete is logged and the trunk leaks; a later delivery finds no record
// to retry, and there is no sweeper.
func (s *Server) releaseEndedCall(r *http.Request, origin hookOrigin, event callEvent) {
	if s.phone == nil {
		return
	}
	callType, callID, split := strings.Cut(event.CallCid, ":")
	if !split {
		s.logger.Debug("a call event named no call", "cid", event.CallCid)
		return
	}
	// The event is about a call in the app that signed it, and only what was made there is
	// released: a call's id is only unique within its app.
	if err := s.phone.ReleaseCall(r.Context(), origin.scope(), callType, callID); err != nil {
		s.logger.Error("could not release an ended call's resources", "call", event.CallCid, "error", err)
	}
	// Every leg of the call ends with it, and is billed for its minutes. A leg whose end is
	// lost here is ended by the sweep, at the longest a call is billed for.
	if err := s.phone.EndLegs(r.Context(), origin.scope(), callType, callID, eventTime(event.CreatedAt)); err != nil {
		s.logger.Error("could not end an ended call's legs", "call", event.CallCid, "error", err)
	}
}

// endRefusedTimeout bounds ending a refused call at Stream, which runs after the hook answers.
const endRefusedTimeout = 10 * time.Second

// refuseArrivingCall dispatches no agent to a call and ends it at Stream at once. Stream's SIP
// bridge has answered the caller by the time the call's session starts (the caller is its
// first participant), so a call left alone would run until the caller hung up, and the vendor
// bills its seconds; it is ended off the request, so the hook still answers at once.
func (s *Server) refuseArrivingCall(ctx context.Context, number store.PhoneNumber, callType, callID, streamSession, why string, attributes ...any) {
	s.logger.Info(why+"; ending it", attributes...)
	if s.phone == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// The caller's leg, its Stream session's, ends with the call, on whichever node Stream's
	// events reach, and is counted failed there. Beside the end, so a slow Redis does not keep the caller on the line.
	go s.phone.Refused(ctx, number.CustomerID, number.StreamAppPK, callType, callID, streamSession)
	go func() {
		ctx, cancel := context.WithTimeout(ctx, endRefusedTimeout)
		defer cancel()
		if err := s.phone.EndCall(ctx, number.CustomerID, number.StreamAppPK, callType, callID); err != nil {
			s.logger.Warn("could not end a refused arriving call; it runs until the caller hangs up",
				append(attributes, "end_error", err)...)
		}
	}()
}

// endCallEpisodes closes the episodes of an ended call and has them summarized off the request
// (omnichannel.Closer.EndCall, T55). Only a call under an agent config with episode_cards record
// or on has one; any other call matches no row, so nothing is written and no Stream is reached, and
// the answer is the 200 it was before. A failure is logged and answered 200 as well: Stream
// retries a non-2xx, and the episode is read by its last lines until it closes.
func (s *Server) endCallEpisodes(r *http.Request, origin hookOrigin, event callEvent) {
	if s.episodes == nil {
		return
	}
	_, callID, split := strings.Cut(event.CallCid, ":")
	if !split {
		return
	}
	// The call id is unique only in the app that signed the event, as releaseEndedCall's is.
	if err := s.episodes.EndCall(r.Context(), origin.scope(), callID); err != nil {
		s.logger.Error("could not close an ended call's episodes", "call", event.CallCid, "error", err)
	}
}

// extractCallEventCaller reads the calling number off the SIP participant the routing rule named.
//
// It is empty when the caller has not been added to the session yet, which is normal: the
// call is dispatched the moment it starts, and the agent joining it will see the participant
// whether or not this did.
func extractCallEventCaller(event callEvent) string {
	return extractPhoneCaller(event).number
}

// parsePhoneNumber is phone.CallerNumber in E.164, as every other number in the API is, when the
// carrier wrote it with 00 for the plus. One that does not say it is international is kept as
// it came, since its country cannot be told.
func parsePhoneNumber(participantID string) (string, bool) {
	number, ok := phone.CallerNumber(participantID)
	if person, err := omnichannel.Phone(number); ok && err == nil {
		return person.Address, true
	}
	return number, ok
}

// phoneCaller is the phone in a call, and its user session there.
type phoneCaller struct {
	number        string
	UserSessionID string
}

// extractPhoneCaller is the first phone among the participants an event lists, or nobody.
func extractPhoneCaller(event callEvent) phoneCaller {
	if event.Call.Session == nil {
		return phoneCaller{}
	}
	for _, participant := range event.Call.Session.Participants {
		if caller, ok := parsePhoneNumber(participant.User.ID); ok {
			return phoneCaller{number: caller, UserSessionID: participant.UserSessionID}
		}
	}
	return phoneCaller{}
}

// phoneJoinedOrLeft starts the leg of a phone that joined a call, which means that a placed call
// or a transfer was answered. It ends and bills the leg of a phone that left. Anybody else, such
// as a participant of a video call in the app, changes no leg when they join or leave. Their leave
// can still end a call after a transfer if only one phone is in it. The function returns false
// when it could not record the join or leave. The leg's minutes are then lost, unless Stream
// delivers the event again.
func (s *Server) phoneJoinedOrLeft(r *http.Request, origin hookOrigin, eventType string, event callEvent) bool {
	if s.phone == nil || event.Participant == nil {
		return true
	}
	callType, callID, split := strings.Cut(event.CallCid, ":")
	if !split {
		return true
	}
	// Anybody's, the agent's above all, says the hook delivers participant events, which a
	// placed call that ends unanswered is checked for.
	if err := s.phone.Heard(r.Context(), origin.scope(), callType, callID); err != nil {
		s.logger.Warn("could not record that the call hook delivers participant events", "call", event.CallCid, "error", err)
	}
	if !event.Participant.phone() {
		if eventType == getstream.EventTypeCallSessionParticipantLeft {
			// No minutes are lost when this fails, so Stream is not asked to deliver the leave again.
			if err := s.phone.OtherLeft(r.Context(), origin.scope(), callType, callID); err != nil {
				s.logger.WarnContext(r.Context(), "could not check who is left in the call; the call continues", "call", event.CallCid, "error", err)
			}
		}
		return true
	}
	participant := event.Participant.UserSessionID
	var err error
	if eventType == getstream.EventTypeCallSessionParticipantJoined {
		number, _ := parsePhoneNumber(event.Participant.User.ID)
		err = s.phone.Connect(r.Context(), origin.scope(), callType, callID, event.SessionID, participant, number,
			eventTime(event.CreatedAt))
	} else {
		err = s.phone.Left(r.Context(), origin.scope(), callType, callID, participant, eventTime(event.CreatedAt))
	}
	if err != nil {
		s.logger.Error("could not record a phone joining or leaving a call; Stream is asked to deliver it again", "type", eventType,
			"call", event.CallCid, "error", err)
		return false
	}
	return true
}

// extractCustomFields narrows the call's custom data to the strings a worker can read.
//
// Stream takes arbitrary JSON there, but everything this service puts on a call is a string,
// and passing nested objects through the socket would make the field's type depend on who
// set it.
func extractCustomFields(custom map[string]any) map[string]string {
	if len(custom) == 0 {
		return nil
	}
	narrowed := make(map[string]string, len(custom))
	for key, value := range custom {
		if text, ok := value.(string); ok {
			narrowed[key] = text
		}
	}
	return narrowed
}
