package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/socketedge"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// socketStart is the first frame on a session socket.
type socketStart struct {
	Type string `json:"type"`
	// SampleRate is the rate of the PCM16 mono audio carried both ways, from
	// socketedge.MinSampleRate to socketedge.MaxSampleRate. Zero means 16 kHz.
	SampleRate int `json:"sample_rate"`
	// Session is what POST /v1/agents/sessions takes, kept raw so decodeSocketSession validates
	// it against the same OpenAPI schema before unmarshaling. call_id may be left out: there is
	// no call to join, so one is made up for the records.
	Session json.RawMessage `json:"session"`
}

// errSocketCall refuses a call named in a socket session's start frame: the socket carries
// the audio, so the session joins no Stream call.
var errSocketCall = invalidRequest("a socket session cannot join a Stream call: remove call")

// errSocketSampleRate refuses a start frame's sample_rate that the socket does not carry.
var errSocketSampleRate = invalidRequest(fmt.Sprintf(
	"sample_rate must be from %d to %d", socketedge.MinSampleRate, socketedge.MaxSampleRate))

// errSocketVoiceEnded refuses voice on a socket session whose voice was stopped: the socket
// was its call, and stopping voice hung that call up.
var errSocketVoiceEnded = invalidRequest("voice of a socket session cannot start again after it stops: open a new socket")

// openSocketSession holds a voice conversation over the socket itself rather than a call.
//
// The caller sends a `start` frame naming the session, the way POST /v1/agents/sessions
// does, and is answered with a `session` frame carrying it. From then on binary frames are
// PCM16 mono at the start frame's rate in both directions: the caller's audio in, and the
// agent's speech out at the pace it would be heard on a call. A `cleared` frame says speech
// already sent was thrown away because the caller cut in. Tool calls and everything else the
// conversation emits go over the session's own events socket, as they would for a call.
//
// The session lasts as long as the socket: closing it, or sending `stop`, ends the
// conversation, and a conversation that ends closes the socket.
//
// It is a socket rather than a field on POST /v1/agents/sessions because the audio has to
// arrive on the connection that holds the session open.
func (s *Server) openSocketSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		writeError(w, errMissingCustomer)
		return
	}
	if s.sessions == nil {
		writeError(w, errNoSessions)
		return
	}

	connection, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Debug("could not upgrade the session socket", "error", err)
		return
	}
	defer connection.Close()
	connection.SetReadLimit(maxSocketMessage)

	// gorilla allows one writer at a time, and the agent's speech, the cleared notices and
	// this handler all write.
	var writing sync.Mutex
	write := func(kind int, payload []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_ = connection.SetWriteDeadline(time.Now().Add(writeWait))
		return stack.Wrap(connection.WriteMessage(kind, payload))
	}
	writeFrame := func(f frame) error {
		payload, err := json.Marshal(f)
		if err != nil {
			return stack.Wrap(err)
		}
		return stack.Wrap(write(websocket.TextMessage, payload))
	}
	// A refusal ends the socket with closeSocket: nothing else reads it yet, and the caller
	// is held to answer the close so the error frame before it is not lost. Its code is
	// noted for the activity record, which would count the 101 as answered. The frame contains
	// the code and type of the failure. POST /v1/agents/sessions answers the same failure with
	// the same code and type. ended is why the socket closed, for its access line.
	refusal := socketEnd{cause: refusedByRouter, code: websocket.ClosePolicyViolation}
	refuse := func(ended socketEnd, failure APIError) {
		noteRefusal(w, failure.Code)
		_ = writeFrame(errorFrame(failure, nil))
		closeSocket(connection, websocket.ClosePolicyViolation, "")
		recordClose(r.Context(), ended)
	}
	failed := socketEnd{cause: serverFailed, code: websocket.ClosePolicyViolation}

	_ = connection.SetReadDeadline(time.Now().Add(startWait))
	// ReadJSON split in two, so that a caller that closed or dropped before its start frame is
	// logged as one rather than as refused.
	const startFirst = "the first frame must be a start frame that sets session"
	_, message, err := connection.NextReader()
	if err != nil {
		refuse(readEnd(err), invalidRequest(startFirst))
		return
	}
	var start socketStart
	if err := json.NewDecoder(message).Decode(&start); err != nil || start.Type != "start" {
		refuse(refusal, invalidRequest(startFirst))
		return
	}
	_ = connection.SetReadDeadline(time.Time{})

	// The start frame carries POST /v1/agents/sessions's body, so it is checked and refused here
	// as it is there, except that a call is refused first (refuseSessionRequest).
	sessionReq, sessionFailure, refused, malformed := decodeSocketSession(ctx, start.Session)
	if malformed {
		refuse(refusal, invalidRequest(startFirst))
		return
	}
	if refused {
		refuse(refusal, sessionFailure)
		return
	}
	identity := reqctx.Identity{
		OrganizationID: OrganizationFrom(ctx),
		AppID:          customerID,
		Caller:         CallerFrom(ctx),
		Kind:           KindFrom(ctx),
		ServerSide:     ServerSideFrom(ctx),
	}
	if failure := controller.RefuseReturnURL(ctx, s.store, identity, sessionReq.ReturnUrl); failure != nil {
		answer, answered := errors.AsType[APIError](failure)
		if !answered {
			s.logger.ErrorContext(ctx, "could not read the app policy of a socket session", "error", failure)
			refuse(failed, internalError())
			return
		}
		refuse(refusal, answer)
		return
	}

	edge, err := socketedge.New(socketedge.Options{
		SampleRate: start.SampleRate,
		Caller:     stt.Participant{ID: "caller", Name: "Caller"},
		Send:       func(pcm []byte) error { return write(websocket.BinaryMessage, pcm) },
		Cleared:    func() { _ = writeFrame(frame{"type": "cleared"}) },
	})
	if err != nil {
		refuse(refusal, errSocketSampleRate)
		return
	}

	config, failure := s.configFor(ctx, customerID, sessionReq.ConfigId, sessionReq.Agent)
	// A failure that is not an APIError comes from the database or from another service. The
	// device gets no text of it.
	answer, answered := errors.AsType[APIError](failure)
	if failure != nil && !answered {
		s.logger.Error("could not read the agent config of a socket session", "error", failure)
		refuse(failed, internalError())
		return
	}
	if failure != nil {
		answer.Message = store.RedactLogText(failure.Error())
		refuse(refusal, answer)
		return
	}
	if failure, refused := s.refuseSocketElsewhere(ctx, customerID, config); refused {
		refuse(refusal, failure)
		return
	}
	if failure, refused := s.sessionFloorRefusal(ctx, sessionReq); refused {
		refuse(refusal, failure)
		return
	}
	spec := controller.NewSessionSpec(sessionReq, identity, config, controller.WithAudioEdge(edge))
	// The route checked session.voice before the upgrade, so it is not counted twice in shadow mode.
	spec.CheckedBefore(permission.Operations[permission.OpenSocketSession])

	created, err := s.sessions.Create(ctx, spec)
	if answer, refused := moneyError(err); refused {
		refuse(refusal, answer)
		return
	}
	// Noted with the codes POST /v1/agents/sessions answers the same failures with.
	if answer, refused := controller.UnknownModel(sessionReq, config, err); refused {
		refuse(refusal, answer)
		return
	}
	if errors.Is(err, session.ErrSessionExists) {
		refuse(refusal, apierr.SessionExists(quote.Value(spec.ID)))
		return
	}
	if err != nil {
		answer, answered := errors.AsType[APIError](refusedRequest(refusalFor(ctx, err)))
		// A failure that is not the caller's mistake can name where the database is. The device
		// gets no text of it.
		if !answered {
			s.logger.Error("could not open a socket session", "error", err)
			refuse(failed, internalError())
			return
		}
		s.logNotConfigured(ctx, customerID, err)
		answer.Message = store.RedactLogText(answer.Message)
		refuse(refusal, answer)
		return
	}
	s.rememberTimezone(ctx, identity, spec)
	owner := OwnerFrom(ctx)
	// Deferred before the session is closed, so it runs once the session has ended.
	var ended socketEnd
	defer func() {
		if ended.cause == sessionEnded {
			ended.endReason = created.EndedFor()
		}
		recordClose(r.Context(), ended)
	}()
	defer func() {
		if _, err := s.sessions.Close(created.ID(), owner); err != nil {
			s.logger.Debug("could not close the socket session", "session", created.ID(), "error", err)
		}
	}()

	if err := writeFrame(frame{"type": "session", "session": renderSession(ctx, created), "sample_rate": edge.SampleRate()}); err != nil {
		ended = socketEnd{cause: clientGone}
		return
	}

	// The conversation ending is the other way the socket closes: the agent hangs up, and
	// reading stops when the connection does. The close waits for the read loop below to take
	// the caller's answer, and this handler waits for it before the connection is closed.
	// When the read loop returns first, on a stop or a broken socket, detaching closes events,
	// so the close is still sent; closeBeforeReader bounds the wait for it to closeWait.
	events, detach := created.Watch()
	readDone := make(chan struct{})
	over := make(chan struct{})
	hungUp := make(chan struct{})
	defer func() {
		close(readDone)
		detach()
		<-hungUp
	}()
	go func() {
		defer close(hungUp)
		for range events {
		}
		close(over)
		closeBeforeReader(connection, websocket.CloseNormalClosure, "the conversation is over", readDone)
		// A caller that never answers leaves the read loop reading; closing ends it.
		_ = connection.Close()
	}()

	for {
		kind, payload, err := connection.ReadMessage()
		if err != nil {
			// The caller's answer to the close sent once the conversation was over is no close of
			// the caller's own.
			select {
			case <-over:
				ended = socketEnd{cause: sessionEnded, code: websocket.CloseNormalClosure}
			default:
				ended = readEnd(err)
			}
			return
		}
		switch kind {
		case websocket.BinaryMessage:
			// The agent left the call, so the conversation is over.
			if err := edge.Hear(payload); err != nil {
				ended = socketEnd{cause: sessionEnded, code: websocket.CloseNormalClosure}
				return
			}
		case websocket.TextMessage:
			var command struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(payload, &command) == nil && command.Type == "stop" {
				// A stop sent once the conversation was over did not end it.
				select {
				case <-over:
					ended = socketEnd{cause: sessionEnded, code: websocket.CloseNormalClosure}
				default:
					ended = socketEnd{cause: closedByClient, code: websocket.CloseNormalClosure}
				}
				return
			}
		}
	}
}
