package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/actingfor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/agentconfig"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/controller"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/validation/field"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/goroutine"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone/outcome"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/danielgtaylor/huma/v2"
)

var errNoSessions = apierr.ErrNoSessions

// configFor finds the config a caller named (agentconfig.Resolve), under customerID.
func (s *Server) configFor(ctx context.Context, customerID string, configID, name *string) (*store.AgentConfig, error) {
	return agentconfig.Resolve(ctx, s.store, s.userTeams, customerID, configID, name)
}

// resumeSession carries a conversation on with what the caller says about its tools.
func (s *Server) resumeSession(ctx context.Context, request *resumeSessionRequest) (*getSessionResponse, error) {
	if failure, refused := actingfor.Refuse(ctx, "ResumeSession"); refused {
		return nil, failure
	}
	var over resumed
	if body := request.Body; body != nil {
		over.toolTimeoutMs = body.ToolTimeoutMs
		if body.Tools != nil {
			declared := declaredTools(*body.Tools)
			if session.OriginOf(ServerSideFrom(ctx), KindFrom(ctx)) == session.OriginDevice {
				if err := session.CheckCallerTools(declared); err != nil {
					return nil, refusedRequest(err)
				}
			}
			over.tools = &declared
		}
	}
	_, sent, failure := s.carryOn(ctx, request.Id, refusedRequest, over)
	switch {
	case failure == nil:
		// Held open for the watcher a resume is followed by, as for a message.
		sent()
	case !errors.Is(failure, sessionNotFound(request.Id)) && !errors.Is(failure, errUnknownSession):
		return nil, failure
	}
	// Answered as a read is, so one that could not be carried on is still the caller's to
	// read, and one that is not theirs is not found either way.
	return s.getSession(ctx, &getSessionRequest{Id: request.Id})
}

// forkSession continues a conversation as a new one.
func (s *Server) forkSession(ctx context.Context, request *forkSessionRequest) (*forkSessionResponse, error) {
	if failure, refused := actingfor.Refuse(ctx, "ForkSession"); refused {
		return nil, failure
	}
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}

	parent, failure := s.storedOrLiveSession(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}

	body := ForkSessionRequest{}
	if request.Body != nil {
		body = *request.Body
	}
	// A named agent on the fork replaces the parent's config wholesale, which is the point:
	// asking the same question of a different agent is the reason to fork.
	config, failure := s.configFor(ctx, customerID, body.ConfigId, body.Agent)
	if failure != nil {
		return nil, failure
	}

	thread, err := s.heldOnThread(ctx, parent)
	if err != nil {
		return nil, err
	}
	// A fork naming no config goes on with its parent's, as the config is now rather than as
	// the parent was opened with. A config deleted since leaves the fork what its parent had;
	// a config that cannot be read fails the fork rather than dropping what it decides. An end
	// user is checked against its team as if they had named it, and a deleted one is refused.
	var current *store.AgentConfig
	currentConfig := func() error {
		if config != nil || s.store == nil || parent.ConfigID() == "" {
			return nil
		}
		teams, err := s.teamsGateFor(ctx, customerID)
		if err != nil {
			return err
		}
		current, err = s.configOpenedWith(ctx, customerID, parent.ConfigID(), teams)
		return err
	}
	// An ended parent's fork is built from it, so it is read first. A live parent's fork, an
	// incognito one or one on a thread is refused by forkSpec before any config is needed.
	if parent.Live == nil && parent.Stored != nil && !thread {
		if err := currentConfig(); err != nil {
			return nil, err
		}
		// A backend naming the fork's project names its tag (Spec.NameProject), whatever the parent's.
		if body.ProjectId == nil || !KindFrom(ctx).IsServer() {
			if err := s.readProjectTag(ctx, parent.Stored); err != nil {
				return nil, err
			}
		}
	}
	spec, err := forkSpec(parent, body, config, current, thread)
	if err != nil {
		return nil, invalidRequest(err.Error())
	}
	spec.ReturnURL, err = controller.CarriedReturnURL(ctx, s.store, customerID, parent.ServerOpened() && KindFrom(ctx).IsServer(), spec.ReturnURL)
	if err != nil {
		return nil, err
	}
	// A live parent's spec lacks what a device's check took out. A fork made from the row starts
	// from the config, so a backend gets the same features both ways.
	s.restoreDropped(ctx, request.Id, &spec)
	// The connector bindings are the config's as it is now, even for a live parent. The
	// session re-resolves the parent's selections against them and against the caller asking
	// for the fork, and drops the ones the config no longer declares. A config deleted since
	// binds nothing, and its fork goes ahead as a fork did before bindings existed.
	if parent.Live != nil {
		if err := currentConfig(); err != nil {
			return nil, err
		}
	}
	if config == nil {
		spec.ConnectorBindings = nil
		if current != nil {
			spec.ConnectorBindings = current.Connectors
		}
	}
	recalled, err := s.recordedHistory(ctx, parent, body, spec.Recall)
	switch {
	case errors.Is(err, store.ErrUnknownResponse):
		return nil, responseNotInConversation(value(body.ResponseId))
	case errors.Is(err, errForkNeedsHistory):
		return nil, invalidRequest(err.Error())
	case err != nil:
		return nil, err
	}
	// A parent whose Stream Chat transcript channel was deleted by retention cannot be forked,
	// so verify the channel is still there after request validation and before creating a fork
	// channel.
	if err := s.requireParentChannel(ctx, customerID, parent); err != nil {
		return nil, err
	}
	if recalled != nil {
		spec.Recall = &session.Recall{Messages: recalled}
	}
	if spec.ForkPoint, err = s.forkPoint(ctx, parent, body); err != nil {
		return nil, err
	}
	spec.CustomerID = customerID
	spec.NameProject(body.ProjectId, KindFrom(ctx))
	spec.Caller = CallerFrom(ctx)
	// The parent's tools go to the fork only for the kind of caller that declared them, as
	// they do for a conversation carried on (rowTools): a backend's tool on its end user's
	// fork would be the device's to answer (Session.seatRuns).
	if spec.CallerKind != KindFrom(ctx) {
		spec.Tools = nil
	}
	spec.CallerKind = KindFrom(ctx)
	spec.Origin = session.OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	if body.Messages == nil || *body.Messages {
		spec.Documents = s.forkedDocuments(ctx, parent, value(body.ResponseId), spec.Caller.UserID)
	}

	created, err := s.sessions.Create(ctx, spec)
	if errors.Is(err, session.ErrNoAgentCallType) {
		return nil, errNoAgentCallType
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, err
	}
	if errors.Is(err, conversation.ErrChannelGone) {
		return nil, conversationExpired(request.Id)
	}
	if err != nil {
		s.logNotConfigured(ctx, customerID, err)
		// The caller gets a fixed message. The request log keeps the error of Stream.
		if errors.Is(err, agent.ErrNoVideo) {
			recordFailure(ctx, err, "")
		}
		return nil, refusedRequest(refusalFor(ctx, err))
	}
	return &forkSessionResponse{Body: renderSession(ctx, created)}, nil
}

// getSessionTokens says what the session's models read and wrote, and what their prompts
// were made of, while it runs and after.
func (s *Server) getSessionTokens(ctx context.Context, request *getSessionTokensRequest) (*getSessionTokensResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	row, err := s.store.Sessions.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoSession, sessionNotFound(request.Id))
	}
	spent, err := s.loadCallTokens(ctx, customerID, sessionSpan(row))
	if err != nil {
		return nil, err
	}
	return &getSessionTokensResponse{Body: *spent}, nil
}

// getSession returns one session, running or ended. A backend is also told what was made of
// it, from the review on its latest call, and what all of it spent.
//
// A user's conversation that is running is the user's to read (canReadSession). Once it has
// ended, a backend reads it from its row whoever it names (storedOrLiveSession), so one that
// ended and is still held here is answered too rather than as no session at all. It is rendered
// from what is held, which says more than the row (the resolved models).
func (s *Server) getSession(ctx context.Context, request *getSessionRequest) (*getSessionResponse, error) {
	found, failure := s.storedOrLiveSession(ctx, request.Id)
	if failure == nil && found.Live != nil && !canReadSession(ctx, found.Live.Spec()) &&
		!(KindFrom(ctx).IsServer() && found.Live.State() == session.Ended) {
		failure = sessionNotFound(request.Id)
	}
	if failure != nil {
		return nil, failure
	}

	var (
		rendered Session
		call     store.Call
		hasCall  bool
	)
	if found.Live != nil {
		rendered = renderSession(ctx, found.Live)
		rendered.PinnedAt = s.livePinnedAt(ctx, found.Live)
	} else {
		var err error
		call, err = s.latestCall(ctx, *found.Stored)
		if err != nil {
			return nil, err
		}
		hasCall = true
		rendered = renderStoredSession(ctx, *found.Stored, call)
	}
	if !KindFrom(ctx).IsServer() || s.store == nil || value(rendered.Incognito) {
		return &getSessionResponse{Body: rendered}, nil
	}
	rendered.CallOutcome = s.callOutcome(ctx, request.Id)
	row := found.Stored
	if row == nil {
		written, err := s.store.Sessions.Get(ctx, OwnerFrom(ctx).CustomerID, request.Id)
		if err != nil {
			s.logger.Warn("could not read a session's row", "session", request.Id, "error", err)
			return &getSessionResponse{Body: rendered}, nil
		}
		row = &written
	}
	// The row's owner wins over the held spec's, as mergeStored says, and a backend has read the
	// row by now. A device reaches a held session only as the spec's owner.
	rendered.OwnerUserId = optional(row.UserID)
	if !hasCall {
		var err error
		call, err = s.latestCall(ctx, *row)
		if err != nil {
			s.logger.Warn("could not read a session's latest call", "session", request.Id, "error", err)
			return &getSessionResponse{Body: rendered}, nil
		}
	}
	if summary := endedSessionSummary(rendered.State, call.Summary, cmp.Or(value(rendered.Description), row.Description)); summary != "" {
		rendered.Summary = &summary
	}
	if call.ReviewNotes != "" {
		rendered.ReviewNotes = &call.ReviewNotes
	}
	rendered.ReviewScore = call.ReviewScore
	var record Call
	s.attachUsage(ctx, OwnerFrom(ctx).CustomerID, sessionSpan(*row), &record)
	rendered.Usage = record.Usage
	return &getSessionResponse{Body: rendered}, nil
}

// endedSessionSummary picks the summary a server-side caller gets for a session, preferring the
// review summary and falling back to the conversation description once the session has ended when
// no review summary is present.
func endedSessionSummary(state SessionState, callSummary, description string) string {
	if callSummary != "" {
		return callSummary
	}
	if state == Ended {
		return description
	}
	return ""
}

// callOutcome is how the call placed for a session ended, nil when none was placed.
func (s *Server) callOutcome(ctx context.Context, sessionID string) *SessionCallOutcome {
	if s.phone == nil {
		return nil
	}
	call, err := s.phone.Outcomes().Read(ctx, OwnerFrom(ctx).CustomerID, sessionID)
	if errors.Is(err, outcome.ErrUnknownCall) {
		return nil
	}
	if err != nil {
		s.logger.Warn("could not read how a session's placed call ended", "session", sessionID, "error", err)
		return nil
	}
	shown := &SessionCallOutcome{AnsweredAt: call.AnsweredAt}
	if call.Outcome != "" {
		decided := CallOutcome(call.Outcome)
		shown.Outcome = &decided
	}
	if duration, ok := call.Duration(); ok {
		seconds := int(duration.Round(time.Second) / time.Second)
		shown.DurationSeconds = &seconds
	}
	return shown
}

// saySession speaks a piece of text without going through the model.
func (s *Server) saySession(ctx context.Context, request *saySessionRequest) (*struct{}, error) {
	found, failure := s.session(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	if found.Spec().Native() {
		return nil, errSayNative
	}

	// Anything else that stops it is the voice's, whose text names its vendor.
	if err := found.Say(ctx, request.Body.Text); err != nil {
		return nil, err
	}
	return nil, nil
}

// errSayNative refuses exact words to a speech-to-speech model, which says what it makes of a
// prompt rather than a script.
var errSayNative = invalidRequest("a speech-to-speech agent cannot say exact words: use respond")

// respondSession answers a piece of text through the model.
func (s *Server) respondSession(ctx context.Context, request *respondSessionRequest) (*respondSessionResponse, error) {
	// It answers once the turn starts, as createResponse does; a voice note's transcription is
	// the turn's cost.
	leaveUncosted(ctx)
	found, sent, failure := s.sessionToAnswer(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	defer sent()
	wires := make([]wireImage, 0, len(value(request.Body.Images)))
	for _, sent := range value(request.Body.Images) {
		wires = append(wires, wireImage{URL: sent.Url, Detail: string(value(sent.Detail))})
	}
	images, err := imagesFromWire(wires)
	if err != nil {
		return nil, invalidContent(err)
	}

	id := value(request.Body.RequestId)
	text, notes, failure := s.withHeardNote(ctx, found, id, request.Body.Text, request.Body.Audio, len(images) > 0, options.LLM{})
	if failure != nil {
		return nil, failure
	}
	if id != "" && found.Durable() {
		receipt, _, err := found.RespondCommand(ctx, id, text, value(request.Body.ClientId), images, options.LLM{}, notes...)
		if err != nil {
			return nil, refusedResponse(err)
		}
		return &respondSessionResponse{Status: http.StatusOK, Body: &CommandReceipt{
			RequestId: receipt.CommandID, UserMessageId: receipt.UserMessageID,
			AssistantMessageId: receipt.AssistantMessageID, State: receipt.State, Duplicate: receipt.Duplicate,
		}}, nil
	}
	if _, err := found.Respond(ctx, text, images, options.LLM{}, images...); err != nil && !errors.Is(err, session.ErrModerationBlocked) {
		return nil, refusedResponse(err)
	}
	return &respondSessionResponse{Status: http.StatusNoContent}, nil
}

// Resolve refuses a respond body that asks nothing, or is over the limit a body with no voice
// note is held to, before the session is looked for.
func (r *RespondRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if err := refuseOversizeWithoutAudio(r.Audio, r.size()); err != nil {
		return []error{err}
	}
	if r.Text == "" && r.Audio == nil && len(value(r.Images)) == 0 {
		return problems(invalid(prefix, "text", "must not be empty if you do not set audio or images", nil))
	}
	return nil
}

// size is what a respond body holds besides a voice note, counted as CreateResponseRequest.size
// counts a createResponse body.
func (r RespondRequest) size() int {
	size := len(r.Text)
	for _, image := range value(r.Images) {
		size += len(image.Url)
	}
	return size
}

// respondSessionResponse is a durable command's receipt, or nothing when the text named no
// command and the model is simply answering.
type respondSessionResponse struct {
	Status int
	Body   *CommandReceipt
}

// interruptSession abandons the reply being spoken.
func (s *Server) interruptSession(ctx context.Context, request *interruptSessionRequest) (*struct{}, error) {
	found, failure := s.session(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}

	found.Interrupt()
	return nil, nil
}

// rewindSession carries a conversation on from the end of one of its responses.
func (s *Server) rewindSession(ctx context.Context, request *rewindSessionRequest) (*struct{}, error) {
	if s.store == nil {
		return nil, errNoStore
	}
	// A conversation kept in Chat that ended is carried on, as a regenerate, an edit or an
	// activation carries it on: its rewind needs the conversation open.
	leaveUncosted(ctx)
	found, sent, failure := s.sessionToAnswer(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	defer sent()

	err := found.Rewind(ctx, session.RecordedIn(s.store), request.Body.ResponseId)
	// A conversation kept in Chat is rewound the way an edit is, and refused the same ways.
	if refused := branchRefused(err); refused != nil {
		return nil, refused
	}
	switch {
	case errors.Is(err, store.ErrUnknownResponse):
		return nil, responseNotInConversation(request.Body.ResponseId)
	case errors.Is(err, session.ErrCannotRewind):
		return nil, invalidRequest(fmt.Sprintf("the session with ID %q cannot rewind because it is incognito or uses a speech-to-speech model", quote.Value(request.Id)))
	case err != nil:
		return nil, err
	}
	return nil, nil
}

// getSessionCommand reports what one durable command ended as, without running anything.
func (s *Server) getSessionCommand(ctx context.Context, request *getSessionCommandRequest) (*getSessionCommandResponse, error) {
	found, failure := s.session(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}

	receipt, err := found.Command(request.RequestId)
	if err != nil {
		return nil, unknownOr(err, conversation.ErrCommandNotFound, commandNotFound(request.RequestId))
	}
	return &getSessionCommandResponse{Body: toCommandReceipt(receipt)}, nil
}

// interruptSessionCommand stops the named command and leaves every other one alone.
func (s *Server) interruptSessionCommand(ctx context.Context, request *interruptSessionCommandRequest) (*interruptSessionCommandResponse, error) {
	found, failure := s.session(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}

	receipt, err := found.InterruptCommand(request.RequestId)
	if errors.Is(err, conversation.ErrCommandNotFound) {
		return nil, commandNotFound(request.RequestId)
	}
	if err != nil {
		// The stop was taken but its durable outcome is not known, so the caller is told
		// to keep the intent and retry this command id rather than that it stopped.
		recordFailure(ctx, err, stack.Trace(err))
		return nil, unavailable("the router cannot read the outcome of the command now: try again with the same request_id")
	}
	return &interruptSessionCommandResponse{Body: toCommandReceipt(receipt)}, nil
}

// toCommandReceipt renders a durable command receipt for the wire.
func toCommandReceipt(receipt conversation.CommandReceipt) CommandReceipt {
	return CommandReceipt{
		RequestId:          receipt.CommandID,
		UserMessageId:      receipt.UserMessageID,
		AssistantMessageId: receipt.AssistantMessageID,
		State:              receipt.State,
		Duplicate:          receipt.Duplicate,
	}
}

// setSessionSettings moves one running session onto other models or another voice. The
// agent config it started from is untouched.
func (s *Server) setSessionSettings(ctx context.Context, request *setSessionSettingsRequest) (*setSessionSettingsResponse, error) {
	found, failure := s.session(ctx, request.Id)
	if failure != nil {
		return nil, failure
	}
	body := request.Body
	settings := session.Settings{
		LLM: body.Llm, STT: body.Stt, TTS: body.Tts, STS: body.Sts,
		Voice: body.Voice, Temperature: body.Temperature, MaxOutputTokens: body.MaxOutputTokens,
	}
	if body.Thinking != nil {
		thinking := string(*body.Thinking)
		settings.Thinking = &thinking
	}
	if body.Verbosity != nil {
		verbosity := string(*body.Verbosity)
		settings.Verbosity = &verbosity
	}
	if err := found.SetSettings(ctx, settings); err != nil {
		return nil, settingsRefused(ctx, err, body.Stt, body.Tts)
	}
	return &setSessionSettingsResponse{Body: renderSession(ctx, found)}, nil
}

// settingsRefused gives the error for the caller when a change of the models of a running
// session fails.
//
// A network, vendor or database failure is a failure of the router. settingsRefused returns it
// unchanged, and the caller gets a 500. A provider key of the app that the router cannot open gets
// the same 503 as in refusedRequest.
//
// When the new model fails the test request, the caller gets a fixed message, and the request log
// keeps the error. A money refusal or a quota refusal of the test request keeps its text.
//
// All other errors are a refusal of the change, and they keep their text. stt and tts are the
// models of the request: one the request did not send came from the session's agent config.
func settingsRefused(ctx context.Context, err error, stt, tts *string) error {
	failed, cannotAnswer := errors.AsType[*agent.CannotAnswerError](err)
	_, moneyRefused := moneyError(err)
	if unknown, ok := errors.AsType[*agent.UnknownModelError](err); ok {
		sent := stt
		if unknown.Model == agent.ModelTTS {
			sent = tts
		}
		from := agentconfig.ModelOfSession
		if value(sent) != "" {
			from = agentconfig.ModelOfRequest
		}
		if answer, refused := agentconfig.ModelRefusal(err, unknown.Model, from); refused {
			return answer
		}
	}
	switch {
	case errors.Is(err, session.ErrCardedToNative):
		return errCardedSessionToNative
	case errors.Is(err, routing.ErrCustomerKeyUnavailable):
		return errProviderKeyUnavailable
	case session.DependencyFailed(err), errors.Is(err, llmrouter.ErrCustomModelKey):
		return err
	case cannotAnswer && !moneyRefused && !errors.Is(err, quota.ErrExhausted):
		recordFailure(ctx, err, "")
		return invalidRequest(fmt.Sprintf("the model %q cannot answer", failed.Target))
	default:
		return invalidRequest(err.Error())
	}
}

// errCardedSessionToNative is what setSessionSettings and updateSession answer a move onto a
// speech-to-speech model of a session that started with the person's episode cards
// (session.ErrCardedToNative).
var errCardedSessionToNative = APIError{Type: ErrorTypeInvalidRequest, Code: codeCardedSessionToNative,
	Message: "a session with episode cards cannot change to a speech-to-speech model: start a new session"}

var errUnknownSession = apierr.ErrUnknownSession

// sessionNotFound is the error for a session that does not belong to the caller. A session that
// never existed gets the same error.
func sessionNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the session with ID %q does not exist", quote.Value(id)))
}

// commandNotFound is the error for a command that this conversation never accepted. A command
// that the caller cannot change gets the same error.
func commandNotFound(requestID string) APIError {
	return notFound(fmt.Sprintf("the command with request_id %q does not exist", quote.Value(requestID)))
}

// responseNotInConversation is the error for a response_id that is not a response of the conversation.
func responseNotInConversation(id string) APIError {
	return notFound(fmt.Sprintf("the response with ID %q is not in the conversation", quote.Value(id)))
}

// session finds a session belonging to the calling customer.
func (s *Server) session(ctx context.Context, id string) (*session.Session, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return nil, errMissingCustomer
	}
	if s.sessions == nil {
		return nil, errNoSessions
	}
	found, ok := s.sessions.Get(id, OwnerFrom(ctx))
	if !ok || !canReadSession(ctx, found.Spec()) {
		return nil, sessionNotFound(id)
	}
	return found, nil
}

// storedOrLiveSession finds a session whether or not it is still running.
//
// Reading back a conversation that ended is the ordinary case for everything that takes a
// session id and does not talk to the agent -- its turns, its items, forking it -- so those
// go through here rather than through session, which only knows about live ones.
//
// A session that ended and one that belongs to somebody else are both reported as not
// found: a different answer for each would make this a way to discover whose an id is.
func (s *Server) storedOrLiveSession(ctx context.Context, id string) (session.Found, error) {
	if _, ok := CustomerFrom(ctx); !ok {
		return session.Found{}, errMissingCustomer
	}
	if s.sessions == nil {
		return session.Found{}, errNoSessions
	}

	owner := OwnerFrom(ctx)
	if live, ok := s.sessions.Get(id, owner); ok {
		return session.Found{Live: live}, nil
	}
	// The store refuses an empty id as an error of its own, which is not ErrNoSession.
	if s.store == nil || id == "" {
		return session.Found{}, sessionNotFound(id)
	}
	row, err := s.storedSession(ctx, owner.CustomerID, id)
	if err != nil {
		return session.Found{}, unknownOr(err, store.ErrNoSession, sessionNotFound(id))
	}
	// The row carries who opened it, which is what the live path checks through the
	// manager. Skipping it here would let one of a customer's users read another's.
	if !owner.Reaches(session.Owner{
		CustomerID: row.CustomerID, UserID: row.UserID, Kind: auth.Kind(row.CallerKind),
	}) {
		return session.Found{}, sessionNotFound(id)
	}
	return session.Found{Stored: &row}, nil
}

// storedSession reads a session's row. The row is written behind the conversation, and stopping
// takes a session out of the live set at once, so one stopped a moment ago may not have a row
// yet: on a miss it waits for the writer and reads again. A row already there is answered at
// once, so a stalled writer holds up only a read that missed.
func (s *Server) storedSession(ctx context.Context, customerID, id string) (store.AgentSession, error) {
	row, err := s.store.Sessions.Get(ctx, customerID, id)
	if err == nil || s.sessions == nil {
		return row, err
	}
	if flushErr := s.sessions.FlushRecords(ctx); flushErr != nil {
		return store.AgentSession{}, flushErr
	}
	return s.store.Sessions.Get(ctx, customerID, id)
}

// reopenSettleGap is how long a reopened conversation's agent stays quiet, with nothing left
// to do, before the message that reopened it is taken as answered.
const reopenSettleGap = 2 * time.Second

// reopenHoldMost bounds how long a reopened conversation is held open for its message.
const reopenHoldMost = 10 * time.Minute

// sessionToAnswer finds the session a message is put to, along with what to call once the
// message is in.
//
// A chat is never over for the person writing in it. Its session ends when the last watcher
// leaves, which says nothing about whether they are done, so one that ended is carried on
// under the same id, on the config it was opened with. It is held open until the agent has
// answered, so a message sent with no socket attached still gets its reply, and then ends
// the way any conversation does once nobody is watching.
func (s *Server) sessionToAnswer(ctx context.Context, id string) (*session.Session, func(), error) {
	return s.carryOn(ctx, id, refusedRequest, resumed{})
}

// resumed is what a resume says over what a conversation runs with. A nil field keeps it.
type resumed struct {
	toolTimeoutMs *int
	// tools replaces the caller's declared tools when not nil, an empty list with none.
	tools *[]harness.Tool
}

// over writes r onto the spec of a conversation being carried on.
func (r resumed) over(spec *session.Spec) {
	spec.ToolTimeoutMs = override(spec.ToolTimeoutMs, r.toolTimeoutMs)
	if r.tools != nil {
		spec.Tools = *r.tools
	}
}

// onto gives a conversation that is still running what of r it can take while it runs: the
// tool timeout. Its tools are the ones it was opened with until it ends and is carried on.
// Only the kind of caller that opened it changes it: a device does not set how long its
// backend's tools are waited for.
func (r resumed) onto(ctx context.Context, running *session.Session) {
	if r.toolTimeoutMs != nil && running.Spec().CallerKind == KindFrom(ctx) {
		running.SetToolTimeout(*r.toolTimeoutMs)
	}
}

// carryOn is sessionToAnswer, with refuse turning the error of a session that could not be carried
// on into the answer: refusedRequest for a request; a scheduled task's delivery keeps the refusal
// itself, to tell money that may not be paid from money that could not be checked (unpaid).
func (s *Server) carryOn(ctx context.Context, id string, refuse func(error) error, over resumed) (*session.Session, func(), error) {
	found, failure := s.session(ctx, id)
	// Only for an end user still in its config's team, running or ended here, as one carried on
	// from its row is.
	if failure == nil {
		if failure = s.refuseOutsideTeam(ctx, found.Spec().CustomerID, found.Spec().ConfigID); failure != nil {
			return nil, nil, failure
		}
	}
	var spec session.Spec
	var otherKind bool
	switch {
	case failure == nil && (found.State() != session.Ended || !found.Spec().PersistConversation):
		if found.State() != session.Ended {
			over.onto(ctx, found)
		}
		return found, func() {}, nil
	case failure == nil:
		// Ended here, so the spec it ran on is still at hand, tools and instructions included.
		// It is carried on in writing, whether or not it ended on a call.
		spec = found.Spec().Written()
		spec.Phone, spec.Edge = nil, nil
		spec.Reopened = found.CreatedAt()
		// A fork cut at a response reads its parent's turns again as one carried on from its
		// row does, so a parent deleted since is not read out of what the fork was opened with.
		// One that cannot be read keeps what it was opened with, and so does one with no cut,
		// which was opened with a read of its parent's channel that nothing recorded can stand
		// in for.
		if spec.ForkPoint != nil && spec.ForkPoint.ResponseID != "" {
			recall, err := s.forkRecall(ctx, store.AgentSession{
				ID: id, CustomerID: spec.CustomerID, ForkedFrom: spec.ForkedFrom, ForkPoint: spec.ForkPoint,
			})
			if err != nil {
				s.unreadForkRecall(ctx, id, err)
			} else {
				spec.Recall = recall
			}
		}
		otherKind = spec.CallerKind != KindFrom(ctx)
		s.restoreDropped(ctx, id, &spec)
	case errors.Is(failure, sessionNotFound(id)):
		if failure = s.refuseHomedElsewhere(ctx, id); failure != nil {
			return nil, nil, failure
		}
		if spec, failure = s.reopenedFromRow(ctx, id); failure != nil {
			return nil, nil, failure
		}
	default:
		return nil, nil, failure
	}
	spec.ReturnURL, failure = controller.CarriedReturnURL(ctx, s.store, spec.CustomerID, spec.ServerOpened, spec.ReturnURL)
	if failure != nil {
		return nil, nil, failure
	}
	spec.Greeting = ""
	spec.CarriedOn(CallerFrom(ctx), KindFrom(ctx))
	// The spec keeps the tools and timeout of the last caller who carried the session on. A caller
	// of another kind gets the ones the row keeps for that kind.
	if otherKind {
		if failure := s.toolsFromRow(ctx, &spec); failure != nil {
			return nil, nil, failure
		}
	}
	over.over(&spec)

	reopened, err := s.sessions.Create(ctx, spec)
	if errors.Is(err, session.ErrSessionExists) || errors.Is(err, conversation.ErrAlreadyOpen) {
		// Another request carried it on first and met this one on the id or on the conversation,
		// which the winner opens before it is held under the id. The one running is the answer,
		// given a resume's timeout rather than losing it; its tools are its own.
		if running := s.carriedOnBy(ctx, id); running != nil {
			over.onto(ctx, running)
			return running, func() {}, nil
		}
	}
	if errors.Is(err, session.ErrSessionExists) {
		found, failure := s.session(ctx, id)
		return found, func() {}, failure
	}
	if errors.Is(err, streamapp.ErrDeploymentAppUnknown) {
		return nil, nil, err
	}
	if errors.Is(err, conversation.ErrChannelGone) {
		return nil, nil, conversationExpired(id)
	}
	if err != nil {
		return nil, nil, refuse(refusalFor(ctx, err))
	}
	events, detach := reopened.Watch()
	return reopened, func() { goroutine.Go(ctx, func() { holdUntilAnswered(reopened, events, detach) }) }, nil
}

// conversationExpired refuses resuming or forking a stored session whose Stream Chat transcript
// channel was deleted by retention.
func conversationExpired(id string) APIError {
	return APIError{
		Type:    ErrorTypeGone,
		Code:    codeConversationExpired,
		Message: fmt.Sprintf("the conversation of session %q has expired: start a new session", quote.Value(id)),
	}
}

// requireParentChannel checks that a forked parent's persisted Stream Chat transcript channel
// still exists, so expired conversations answer 410 conversation_expired instead of resurrecting
// turns from Postgres agent_responses or leaving an empty fork channel behind.
func (s *Server) requireParentChannel(ctx context.Context, customerID string, parent session.Found) error {
	var cid, agentID string
	switch {
	case parent.Live != nil:
		cid, agentID = parent.Live.Spec().ConversationID, parent.Live.Spec().AgentID
	case parent.Stored != nil:
		cid, agentID = parent.Stored.ConversationID, parent.Stored.AgentID
	}
	if cid == "" {
		return nil
	}
	service, err := s.sessions.Conversations()
	if err != nil {
		return nil
	}
	_, err = service.HistoryForCaller(ctx, customerID, agentID, cid, "", CallerFrom(ctx).UserID)
	if errors.Is(err, conversation.ErrChannelGone) {
		return conversationExpired(parent.ID())
	}
	return nil
}

// errSessionElsewhere is a session carried on outside the shard it lives in, which has its
// rows. onOwningNode sends a request about one there; what reaches here did not come that way.
var errSessionElsewhere = conflict("the session is in another region")

// refuseHomedElsewhere refuses to carry on a session that lives in another shard.
func (s *Server) refuseHomedElsewhere(ctx context.Context, id string) error {
	if s.store == nil {
		return nil
	}
	customer, _ := CustomerFrom(ctx)
	home, err := s.store.SessionHomes.Elsewhere(ctx, customer, id)
	if err != nil {
		return err
	}
	if home != "" {
		return errSessionElsewhere
	}
	return nil
}

// toolsFromRow gives spec, ended here and last carried on by another kind of caller, the tools
// and timeout its row keeps. The row keeps them for the kind of caller that opened it
// (Sessions.Upsert), so a device carrying on its backend's conversation leaves the backend
// its tools. With no row it has no tools.
func (s *Server) toolsFromRow(ctx context.Context, spec *session.Spec) error {
	spec.Tools = nil
	if s.store == nil {
		return nil
	}
	// As for reopenedFromRow: a failed flush reads the row as it is.
	_ = s.sessions.FlushRecords(ctx)
	row, err := s.store.Sessions.Get(ctx, spec.CustomerID, spec.ID)
	if errors.Is(err, store.ErrNoSession) {
		return nil
	}
	if err != nil {
		return err
	}
	rowTools(ctx, spec, row)
	return nil
}

// errProjectTagUnread refuses to carry on or fork a session whose project tag a shard that did
// not answer may say.
var errProjectTagUnread = unavailable("the router cannot read the project tag of the session now: try again later")

// readProjectTag gives row the project tag its usage has (store.Sessions.ReadProjectTag).
func (s *Server) readProjectTag(ctx context.Context, row *store.AgentSession) error {
	err := s.store.Sessions.ReadProjectTag(ctx, row)
	if errors.Is(err, store.ErrProjectTagUnread) {
		// A caller that hung up cuts the read off, which says nothing of a shard.
		if !errors.Is(ctx.Err(), context.Canceled) {
			s.logger.Error("could not read a session's project tag", "session", row.ID, "error", err)
		}
		return errProjectTagUnread
	}
	return err
}

// rowTools gives spec the caller's tools and how long they are waited for, as row keeps them.
// The tools go only to the kind of caller that declared them: a backend's tool carried on by
// its end user's device would be the device's to answer (Session.seatRuns).
func rowTools(ctx context.Context, spec *session.Spec, row store.AgentSession) {
	spec.ToolTimeoutMs = row.ToolTimeoutMs
	spec.Tools = nil
	if row.CallerKind == string(KindFrom(ctx)) {
		spec.Tools = session.DeclaredTools(row.CallerTools)
	}
}

// reopenRaceWait bounds how long a request that lost a reopen waits for the winner to be held.
// A conversation open under another id is never held under this one, and is refused after it.
const reopenRaceWait = 3 * time.Second

// carriedOnBy is the session another request is carrying id on in, once it is held and still
// running, or nil if none is within reopenRaceWait.
func (s *Server) carriedOnBy(ctx context.Context, id string) *session.Session {
	ctx, cancel := context.WithTimeout(ctx, reopenRaceWait)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if running, failure := s.session(ctx, id); failure == nil && running.State() != session.Ended {
			return running
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// reopenedFromRow is the spec a text session that ended in another process is carried on
// with: the config it was opened with, and what its row remembers about it.
func (s *Server) reopenedFromRow(ctx context.Context, id string) (session.Spec, error) {
	// A resume's timeout given to the session just before it ended may still be on its way to
	// the row. A failed flush reads the row as it is.
	_ = s.sessions.FlushRecords(ctx)
	stored, failure := s.storedOrLiveSession(ctx, id)
	if failure != nil {
		return session.Spec{}, failure
	}
	row := stored.Stored
	if row == nil || row.ConversationID == "" || row.UserID != CallerFrom(ctx).UserID {
		return session.Spec{}, sessionNotFound(id)
	}
	spec, failure := s.configSpec(ctx, row.CustomerID, row.ConfigID)
	if failure != nil {
		return session.Spec{}, failure
	}
	spec.ID = row.ID
	spec.Reopened = row.CreatedAt
	spec.CustomerID = row.CustomerID
	// The row keeps the kind that opened the session, and a reopen does not change it.
	spec.BackendOpened = !session.DeviceKind(auth.Kind(row.CallerKind))
	spec.ServerOpened = auth.Kind(row.CallerKind).IsServer()
	spec.Text = true
	spec.PersistConversation = true
	spec.ConversationID = row.ConversationID
	spec.Title, spec.Description = row.Title, row.Description
	if err := s.readProjectTag(ctx, row); err != nil {
		return session.Spec{}, err
	}
	spec.KeepProject(*row)
	spec.KeepTags(*row)
	spec.Custom = row.Custom
	spec.ModelOverwrites = row.ModelOverwrites
	if row.ResumeHistory != (store.ResumeHistory{}) {
		spec.ResumeHistory = row.ResumeHistory
	}
	if !row.FloorControl.IsZero() {
		spec.FloorControl = row.FloorControl
	}
	spec.ForkedFrom, spec.ForkPoint = row.ForkedFrom, row.ForkPoint
	// One whose parent cannot be read goes on with its own turns alone.
	recall, err := s.forkRecall(ctx, *row)
	if err != nil {
		s.unreadForkRecall(ctx, row.ID, err)
	}
	spec.Recall = recall
	// The caller's tools and how long they are waited for go on with the chat, as they do
	// for one carried on in the process that held it (Spec.Written).
	rowTools(ctx, &spec, *row)
	spec.MaxToolRounds = row.MaxToolRounds
	// Its memory too, which its conversation is kept under: without it the conversation would
	// refuse to open. It goes through Create as one carried on in the process that held it does.
	if kept := row.MemoryScope; kept != nil {
		spec.KeepMemory(session.MemorySpec{UserID: kept.UserID, AppID: kept.AppID, Filter: kept.Filter})
	}
	// The caller's connections go on with the chat; the session checks each against the
	// config as it is now and the caller asking, as it did when the chat opened.
	spec.ConnectorSelections = toConnectorSelections(*row)
	// And so do their consents, back to the page the chat was opened with.
	spec.ReturnURL = row.ReturnURL
	spec.NoUI = row.NoUI
	// Its usage stays under the key and categories it was opened with. The user is the one
	// asking, who is the row's own; the organization and its tier are as they are now.
	if row.APIKey != "" {
		spec.Attribution = routing.AttributionFrom(ctx)
		spec.Attribution.APIKey, spec.Attribution.UsageCategories = row.APIKey, row.UsageCategories
	}
	// Its team too: the one it was opened under is in those categories, and a team the config
	// was tagged with since does not move a conversation already under way.
	spec.Team = ""
	// Voice goes back to the Stream call it was last on once started.
	call, err := s.store.Calls.LastVoiced(ctx, row.CustomerID, row.ID)
	if err != nil && !errors.Is(err, store.ErrNoCall) {
		return session.Spec{}, err
	}
	return spec.Holding(session.Call{Type: call.CallType, ID: call.CallID}), nil
}

// restoreDropped gives a backend the features that the check took out of a device's session, as
// the session's config has them now. A backend is not checked, so it gets the same features when
// the session is read from its row. When the config cannot be read, for example because it was
// deleted, the spec keeps the features it has. id names the session in the log line.
func (s *Server) restoreDropped(ctx context.Context, id string, spec *session.Spec) {
	if session.DeviceKind(KindFrom(ctx)) || !spec.HasDroppedFeatures() {
		return
	}
	config, err := s.configSpec(ctx, spec.CustomerID, spec.ConfigID)
	if err != nil {
		if s.restoreLogs.Due(spec.CustomerID, time.Minute) {
			s.logger.WarnContext(ctx, "could not read a session's config, so its backend gets the features a device had",
				"session", id, "error", err)
		}
		return
	}
	spec.RestoreDropped(config)
}

// configSpec is the spec that the agent config configID makes. A session of no config has an empty id and an empty spec.
func (s *Server) configSpec(ctx context.Context, customerID, configID string) (session.Spec, error) {
	if configID == "" {
		return session.Spec{}, nil
	}
	config, failure := s.configFor(ctx, customerID, &configID, nil)
	if failure != nil {
		return session.Spec{}, failure
	}
	spec := session.FromConfig(*config)
	actAs(&spec, config.Identity)
	return spec, nil
}

// forkRecall is the history a fork carried on reads out of its parent again: the parent's
// recorded turns on the path to the response the fork was cut at, as they stood then, whatever
// the parent said, rewound or regenerated since. A whole fork was cut at its parent's last
// response when it was made (forkSession), so the parent's later turns are not its. A fork
// that carried none, one of a parent that had recorded nothing, and one made before its fork
// point was kept have none.
//
// A parent deleted since, or its response at the cut, leaves the fork without its parent's
// turns: what was deleted is not handed to a model again. A read that fails is the error,
// which the caller copes with rather than refuse the fork its own turns.
func (s *Server) forkRecall(ctx context.Context, fork store.AgentSession) (*session.Recall, error) {
	point := fork.ForkPoint
	if fork.ForkedFrom == "" || point == nil || !point.Messages || point.ResponseID == "" || s.store == nil {
		return nil, nil
	}
	parent, err := s.store.Sessions.Get(ctx, fork.CustomerID, fork.ForkedFrom)
	if errors.Is(err, store.ErrNoSession) {
		if s.forkRecallLogs.Due("deleted:"+fork.CustomerID, time.Minute) {
			s.logger.InfoContext(ctx, "a reopened fork's parent was deleted; it goes on without its parent's turns",
				"session", fork.ID, "parent", fork.ForkedFrom)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	exchanges, err := s.store.Responses.ExchangesAt(ctx, fork.CustomerID, parent.ID, point.ResponseID)
	if errors.Is(err, store.ErrUnknownResponse) {
		if s.forkRecallLogs.Due("deleted:"+fork.CustomerID, time.Minute) {
			s.logger.InfoContext(ctx, "a reopened fork's fork point was deleted; it goes on without its parent's turns",
				"session", fork.ID, "parent", parent.ID, "response", point.ResponseID)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(exchanges) == 0 {
		return nil, nil
	}
	return &session.Recall{Messages: session.HistoryOf(exchanges)}, nil
}

// unreadForkRecall logs a reopened fork whose parent's turns could not be read, at most once a
// minute per app: every reopen of every fork of that app would say so while the store is down.
func (s *Server) unreadForkRecall(ctx context.Context, fork string, err error) {
	if customer, _ := CustomerFrom(ctx); s.forkRecallLogs.Due(customer, time.Minute) {
		s.logger.WarnContext(ctx, "could not read a reopened fork's parent turns", "session", fork, "error", err)
	}
}

// toConnectorSelections are the connections a stored session's caller chose for its session bindings.
func toConnectorSelections(row store.AgentSession) []session.ConnectorSelection {
	var chosen []session.ConnectorSelection
	for _, selection := range row.ConnectorSelections {
		chosen = append(chosen, session.ConnectorSelection{Name: selection.Name, ConnectionID: selection.ConnectionID})
	}
	return chosen
}

// holdUntilAnswered keeps a watcher on a reopened conversation until its agent settles.
func holdUntilAnswered(reopened *session.Session, events <-chan session.Event, detach func()) {
	defer detach()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	most := time.After(reopenHoldMost)
	last := time.Now()
	for {
		select {
		case _, open := <-events:
			if !open {
				return
			}
			last = time.Now()
		case <-most:
			return
		case <-ticker.C:
			if time.Since(last) >= reopenSettleGap && !reopened.Busy() {
				return
			}
		}
	}
}

// latestCalls is the latest call of each session found only as a row, by session id.
func (s *Server) latestCalls(ctx context.Context, found []session.Found) (map[string]store.Call, error) {
	var ids []string
	for _, one := range found {
		if one.Live == nil && one.Stored != nil {
			ids = append(ids, one.Stored.ID)
		}
	}
	if len(ids) == 0 || s.store == nil {
		return nil, nil
	}
	return s.store.Calls.Latest(ctx, OwnerFrom(ctx).CustomerID, ids)
}

// latestCall is the latest call of one stored session, zero when it has none.
func (s *Server) latestCall(ctx context.Context, row store.AgentSession) (store.Call, error) {
	calls, err := s.latestCalls(ctx, []session.Found{{Stored: &row}})
	return calls[row.ID], err
}

// renderSessions renders a query's results, taking the live half where there is one: a session
// in flight knows what routing resolved its models to, which the row does not carry. calls
// is the latest call of each session found only as a row.
func renderSessions(ctx context.Context, found []session.Found, calls map[string]store.Call) []Session {
	listed := make([]Session, 0, len(found))
	for _, one := range found {
		switch {
		case one.Live != nil:
			rendered := renderSession(ctx, one.Live)
			// A live session that also has a row takes the row's afterthoughts: a title
			// somebody set from another tab is on the row and not on the running spec.
			if one.Stored != nil {
				mergeStored(&rendered, one.Stored)
			}
			listed = append(listed, rendered)
		case one.Stored != nil:
			listed = append(listed, renderStoredSession(ctx, *one.Stored, calls[one.Stored.ID]))
		}
	}
	return listed
}

// actAs gives a session the user its config's identity sets wherever it named none.
func actAs(spec *session.Spec, identity store.AgentIdentity) { controller.ActAs(spec, identity) }

// declaredTools are the caller's own tools, as a session's model is offered them.
func declaredTools(tools []SessionTool) []harness.Tool {
	declared := make([]harness.Tool, 0, len(tools))
	for _, tool := range tools {
		declared = append(declared, controller.ToHarnessTool(tool))
	}
	return declared
}

// renderSession renders a session for whoever makes the request: its instructions go only to a backend.
func renderSession(ctx context.Context, found *session.Session) Session {
	return controller.RenderSession(ServerSideFrom(ctx), found)
}

// renderStoredSession renders a session that ended, from the row that outlived it and its latest
// call.
//
// The resolved models are absent rather than guessed. The row carries what the session was
// asked to use, not what routing picked on each turn, and reporting the request as though it
// were the answer would have a caller reading a failover that happened as a model that ran.
func renderStoredSession(ctx context.Context, row store.AgentSession, call store.Call) Session {
	rendered := Session{
		Id:        row.ID,
		CallId:    call.CallID,
		CallType:  call.CallType,
		UserId:    call.AgentUserID,
		AgentId:   row.AgentID,
		State:     Live,
		CreatedAt: row.CreatedAt,
	}
	if row.State == store.SessionClosed {
		rendered.State = Ended
	}
	rendered.Region = optional(row.Region)
	// A session whose latest call had no Stream call was held in writing.
	if call.CallID == "" {
		text := true
		rendered.Text = &text
	}
	if row.ConversationID != "" {
		rendered.ConversationId = &row.ConversationID
	}
	if ServerSideFrom(ctx) && call.Instructions != "" {
		rendered.Instructions = &call.Instructions
	}
	mergeStored(&rendered, &row)
	return rendered
}

// mergeStored writes what only the row knows onto a rendered session: the labels, and when
// and why it ended.
func mergeStored(rendered *Session, row *store.AgentSession) {
	// A live session knows its modality before the row that records it.
	if rendered.Modality == "" {
		rendered.Modality = SessionModality(row.Modality)
	}
	// The row's owner wins over the held spec's, since claiming a guest moves the row and not the
	// session a process holds.
	rendered.OwnerUserId = optional(row.UserID)
	if row.AgentName != "" {
		rendered.Agent = &row.AgentName
	}
	if row.ConfigID != "" {
		rendered.ConfigId = &row.ConfigID
	}
	if row.Title != "" {
		rendered.Title = &row.Title
	}
	if row.Description != "" {
		rendered.Description = &row.Description
	}
	if row.Project != "" {
		rendered.ProjectId = &row.Project
	}
	if row.Team != "" {
		rendered.Team = &row.Team
	}
	if len(row.Custom) > 0 {
		custom := row.Custom
		rendered.Custom = &custom
	}
	if row.ForkedFrom != "" {
		rendered.ForkedFrom = &row.ForkedFrom
	}
	if !row.ModelOverwrites.Empty() {
		rendered.ModelOverwrites = renderModelOverwrites(row.ModelOverwrites)
	}
	rendered.ClosedAt = row.ClosedAt
	rendered.EndReason = toEndReason(row.EndReason)
	if info, known := session.EndReason(row.EndReason).Info(); known {
		fault, stage := SessionEndFault(info.Fault), SessionEndStage(info.Stage)
		rendered.EndFault, rendered.EndStage = &fault, &stage
	}
	rendered.LastResponseAt = row.LastResponseAt
	rendered.PinnedAt = row.PinnedAt
}

type (
	SessionEndReason = schema.SessionEndReason
	SessionEndFault  = schema.SessionEndFault
	SessionEndStage  = schema.SessionEndStage
)

// toStoreModelOverwrites converts wire model overwrites to the store representation.
func toStoreModelOverwrites(sent ModelOverwrites) store.ModelOverwrites {
	return controller.ToStoreModelOverwrites(sent)
}

// renderModelOverwrites renders held model overwrites back to the wire representation.
func renderModelOverwrites(held store.ModelOverwrites) *ModelOverwrites {
	return controller.RenderModelOverwrites(held)
}

// forkSpec is the parent's spec with the fork's request written over it.
//
// The parent is read from whichever half of Found has it. A live parent is preferable -- it
// carries the whole spec, tools and skills included -- but a conversation worth continuing
// has usually ended, so the row has to be enough on its own. thread is whether the parent's
// conversation is held on a thread channel (heldOnThread). current is the parent's own config
// as it is now, nil when the parent had none or it was deleted since.
func forkSpec(parent session.Found, request ForkSessionRequest, config, current *store.AgentConfig, thread bool) (session.Spec, error) {
	var spec session.Spec
	var parentID string
	// What the fork reads its history out of, which is the parent's channel and the agent
	// id that channel belongs to rather than whichever agent the fork runs as.
	var recall *session.Recall

	switch {
	case parent.Live != nil:
		// A fork is held in writing whatever the parent is doing: one person talks to one
		// agent, and voice is started on the fork when it is wanted there.
		// The fork's own call is agent:<fork id>, never the call the parent was on.
		spec = parent.Live.Spec().Written().Holding(session.Call{})
		spec.Phone, spec.Edge = nil, nil
		// Nor what the parent was as one conversation: the placed call it was, the hand-out it
		// answered, and when it first opened if it was carried on.
		spec.Voicemail, spec.Navigating = nil, false
		spec.CampaignID, spec.ContactID = "", ""
		spec.Dispatched, spec.HandedOutBy = false, ""
		spec.Reopened = time.Time{}
		parentID = parent.Live.ID()
		if spec.Incognito {
			return session.Spec{}, stack.Wrap(errors.New("an incognito session cannot be forked"))
		}
		if spec.ConversationID != "" {
			recall = &session.Recall{AgentID: spec.AgentID, ConversationID: spec.ConversationID}
		}
	case parent.Stored != nil:
		// The row keeps none of what the config decides but the models the parent was given
		// in place of the config's, so the fork runs on the config as it is now, the way a
		// reopened conversation does (reopenedFromRow).
		row := parent.Stored
		spec = session.Spec{AgentName: row.AgentName, ConfigID: row.ConfigID}
		if current != nil {
			spec = session.FromConfig(*current)
			actAs(&spec, current.Identity)
		}
		spec.Text = true
		// The conversation goes on after its history, which a greeting would interrupt:
		// a reopen says none either (sessionToAnswer).
		spec.Greeting = ""
		spec.Title, spec.Description = row.Title, row.Description
		spec.KeepProject(*row)
		spec.KeepTags(*row)
		spec.Custom, spec.ModelOverwrites = row.Custom, row.ModelOverwrites
		spec.ConnectorSelections = toConnectorSelections(*row)
		spec.ReturnURL = row.ReturnURL
		spec.NoUI = row.NoUI
		parentID = row.ID
		if row.ConversationID != "" {
			recall = &session.Recall{AgentID: row.AgentID, ConversationID: row.ConversationID}
		}
	default:
		return session.Spec{}, stack.Wrap(errors.New("the session has no conversation to fork"))
	}
	// A thread channel's conversation is everyone's in the external thread (Spec.Shared). A
	// fork would carry their words into a conversation one caller owns, outside the thread
	// and the shared session's connector rule, so none is made, whoever asks: the backend
	// carries on in the thread by opening it again by its agent id (session.Manager.resolveThreadChannel).
	if thread {
		return session.Spec{}, stack.Wrap(errors.New("the conversation of a thread channel cannot be forked"))
	}

	// A config named on the fork replaces the parent's models wholesale rather than merging
	// with them, because asking the same question of a different agent is the reason to
	// fork and a half-replaced agent would be neither one.
	if config != nil {
		fresh := session.FromConfig(*config)
		actAs(&fresh, config.Identity)
		fresh.Text = true
		fresh.Title, fresh.Description = spec.Title, spec.Description
		fresh.Project, fresh.ProjectTag, fresh.Custom = spec.Project, spec.ProjectTag, spec.Custom
		fresh.ConnectorSelections = spec.ConnectorSelections
		fresh.ReturnURL = spec.ReturnURL
		fresh.NoUI = spec.NoUI
		fresh.ToolTimeoutMs = spec.ToolTimeoutMs
		spec = fresh
	}

	spec.ForkedFrom = parentID
	spec.Forked(parent.BackendOpened())
	spec.Title = override(spec.Title, request.Title)
	spec.Description = override(spec.Description, request.Description)
	spec.ToolTimeoutMs = override(spec.ToolTimeoutMs, request.ToolTimeoutMs)
	spec.Incognito = value(request.Incognito)
	if request.Custom != nil {
		spec.Custom = *request.Custom
	}
	if request.ModelOverwrites != nil {
		spec.ModelOverwrites = toStoreModelOverwrites(*request.ModelOverwrites)
	}

	// The fork is its own conversation, so it gets its own channel and its own agent id:
	// sharing the parent's would have two sessions writing into one transcript.
	spec.ID = ""
	spec.ConversationID = ""
	spec.AgentID, spec.AgentIDName = "", ""

	// History comes across by default: the usual reason to fork is to carry on from what was
	// already said. It needs a channel at both ends -- the parent's to read and the fork's to
	// write -- and a parent that kept none has none to hand over. Recall is cleared rather than
	// inherited, so a fork of a fork reads its own parent and not its grandparent. The parent's
	// channel holds only the parent's own turns, not the ones it was forked with, so the
	// grandparent's turns do not come across.
	spec.PersistConversation = true
	spec.Recall = nil
	if recall != nil && (request.Messages == nil || *request.Messages) {
		spec.PersistConversation = true
		spec.Recall = recall
	}
	// Nothing said before the parent opened comes across either.
	if request.Messages != nil && !*request.Messages {
		spec.History = nil
	}
	return spec, nil
}

// forkPoint is where a fork's history out of its parent stops, kept on its row so the fork reads
// the same history when it is carried on (forkRecall): the response the request named, or for
// a fork of all of it the parent's last response now, so the parent's later turns are never
// the fork's. A parent that has recorded no response yet has no cut.
func (s *Server) forkPoint(ctx context.Context, parent session.Found, request ForkSessionRequest) (*store.ForkPoint, error) {
	point := &store.ForkPoint{Messages: request.Messages == nil || *request.Messages, ResponseID: value(request.ResponseId)}
	if !point.Messages || point.ResponseID != "" || s.store == nil {
		return point, nil
	}
	// A running parent may have answered something the writer has not caught up with yet.
	if parent.Live != nil {
		if err := parent.Live.FlushRecords(ctx); err != nil {
			return nil, err
		}
	}
	leaf, err := s.store.Responses.ActiveLeaf(ctx, OwnerFrom(ctx).CustomerID, parent.ID())
	if err != nil {
		return nil, err
	}
	point.ResponseID = leaf
	return point, nil
}

var errForkNeedsHistory = errors.New("response_id must not be set when messages is false")

// recordedHistory is the history a fork reads out of what its parent recorded rather than
// out of a Chat channel: up to the named response, or all of it for a parent that kept no
// channel to read. Nil leaves the fork carrying whatever forkSpec decided.
func (s *Server) recordedHistory(ctx context.Context, parent session.Found, request ForkSessionRequest, recall *session.Recall) ([]llm.Message, error) {
	carry := request.Messages == nil || *request.Messages
	responseID := value(request.ResponseId)
	switch {
	case responseID != "" && !carry:
		return nil, stack.Wrap(errForkNeedsHistory)
	case responseID == "" && (!carry || recall != nil):
		return nil, nil
	case s.store == nil && responseID != "":
		return nil, errNoStore
	case s.store == nil:
		return nil, nil
	}

	// A running parent may have said something the writer has not caught up with yet.
	if parent.Live != nil {
		if err := parent.Live.FlushRecords(ctx); err != nil {
			return nil, err
		}
	}
	exchanges, err := s.store.Responses.Exchanges(ctx, OwnerFrom(ctx).CustomerID, parent.ID(), responseID)
	if err != nil {
		return nil, err
	}
	if len(exchanges) == 0 && responseID == "" {
		return nil, nil
	}
	return session.HistoryOf(exchanges), nil
}

// forkedDocuments are the files a fork carries from its parent's conversation: those sent up to
// the turn it stops at, and only when the person forking it is the one who sent them. Anybody
// else's fork, a server's included, carries the words and not the files.
//
// Files that cannot be read leave the fork without them rather than unopened, as a session's
// other records do, and say so in the log.
func (s *Server) forkedDocuments(ctx context.Context, parent session.Found, until, owner string) []store.ConversationDocument {
	if s.store == nil {
		return nil
	}
	scope := store.DocumentScope{SessionID: parent.ID(), Owner: owner, UntilResponse: until}
	switch {
	case parent.Live != nil:
		scope.ConversationID = parent.Live.Spec().ConversationID
	case parent.Stored != nil:
		scope.ConversationID = parent.Stored.ConversationID
	}
	documents, err := s.store.ConversationDocuments.Select(ctx, OwnerFrom(ctx).CustomerID, scope)
	if err != nil {
		s.logger.Error("could not read the files a fork carries", "session", parent.ID(), "error", err)
		return nil
	}
	return documents
}

// value reads an optional field, which the generated types carry as pointers.
func value[T any](pointer *T) T {
	return schema.Value(pointer)
}

// override prefers what the request said over what the config did. An omitted field is
// the config's to decide, which is the whole point of naming one.
func override[T any](base T, requested *T) T {
	return schema.Override(base, requested)
}

// Persistent personal sessions use the same caller binding as their Chat channel.
func canReadSession(ctx context.Context, spec session.Spec) bool {
	return !spec.PersistConversation || spec.Caller.UserID == CallerFrom(ctx).UserID
}

// registerSessions declares the operations served in sessions.go.
func (s *Server) registerSessions(route *apirouting.Router) {
	route.Get("/agents/sessions/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSession",
		Summary:     "Get a session",
		Description: "Returns the session, also after it ends. A server-side caller also gets the summary, " +
			"the review, the usage and the instructions. " +
			"For a session of another caller, the response is a 404. " +
			"A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Responses: map[string]*huma.Response{
			"200": {Description: "The session"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getSession))
	route.Get("/agents/sessions/{id}/tokens", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSessionTokens",
		Summary:     "Get the tokens of a session",
		Description: "Returns the tokens that the models of the session received and generated, while the session runs " +
			"and after it ends. The parts of each prompt are estimates, and they add up to the input tokens. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The tokens of the session"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getSessionTokens))
	route.Post("/agents/sessions/{id}/fork", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "forkSession",
		Summary:     "Fork a session",
		Description: "Creates a session from another session, with its history by default. " +
			"A fork of a running session uses the settings of the parent. A fork of a session that ended uses " +
			"the agent config as it is now and the model_overwrites of the parent. " +
			"The fields of the request replace these settings. The parent does not change. " +
			"You cannot fork an incognito session. A client device can call it.",
		Extensions:    map[string]any{clientAccessibleExtension: true},
		DefaultStatus: http.StatusCreated,
		Responses: map[string]*huma.Response{
			"201": {Description: "The new session"},
			"403": errorResponse("A client device set `model_overwrites`, or the caller cannot use the agent config"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone},
	}, s.forkSession))
	route.Post("/agents/sessions/{id}/resume", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "resumeSession",
		Summary:     "Resume a session",
		Description: "Continues a text conversation under its own ID, as respondSession does, and returns the session " +
			"as getSession does. A session that ended continues with its tools and tool_timeout_ms, unless the " +
			"request sets them. If a caller of the same kind opened a running session, the session uses " +
			"tool_timeout_ms for the next tool calls. A running session ignores tools. To change its tools, " +
			"resume it again after it ends. A client device can call it.",
		Extensions: map[string]any{clientAccessibleExtension: true},
		Errors:     []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone},
	}, s.resumeSession))
	route.Post("/agents/sessions/{id}/rewind", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "rewindSession",
		Summary:     "Rewind a session",
		Description: "Makes the conversation continue from the end of the response. The agent stops the current " +
			"reply, and the later responses are marked rewound. " +
			"If the session is incognito or uses a speech-to-speech model, the response is a 400. " +
			"For a conversation in Stream Chat, the later messages become a branch. " +
			"A rewind counts toward the limit of 100 edit and regenerate points of the conversation. " +
			"If the limit is reached, the response is a 409 branch_limit_reached. " +
			"If an earlier switch is unfinished, the response is a 409 switch_unfinished. " +
			"The response is a 400 in these cases: the conversation is in a thread, a dispatch worker answers the " +
			"conversation, the conversation is shared with the members of its channel, or the session is on a call. " +
			"If the messages of the response have no branch mark, for example a turn spoken on a call, " +
			"the response is a 400. " +
			"A client device can call it.",
		Extensions:    map[string]any{clientAccessibleExtension: true},
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The conversation continues from the end of the response"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusGone},
	}, s.rewindSession))
	route.Post("/agents/sessions/{id}/say", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "saySession",
		Summary:     "Speak a text",
		Description: "Makes the agent speak the text without the LLM, for example a greeting. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The agent started to speak the text"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.saySession))
	route.Post("/agents/sessions/{id}/respond", apirouting.LegacyHumaController(huma.Operation{
		OperationID:     "respondSession",
		MaxBodyBytes:    maxInlineAudioBody,
		BodyReadTimeout: uploadReadTimeout,
		Summary:         "Answer a message",
		Description: "Makes the model answer the text as a message from the user. A session that ended with " +
			"a Stream Chat conversation opens again in text, with the same ID and the current version of its agent " +
			"config. For a session that ended with no Stream Chat conversation, the response is a 404. The router transcribes a voice note in audio before the turn starts. " +
			"With a request_id, the router uploads the photos and the voice note to the message of the person. " +
			"In a Stream Chat session, with a request_id or with no text, images must be data URIs. The list must then have 8 items or fewer. " +
			"The request fails if the agent has no vision skill and no LLM that accepts images. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The durable command. Only a new command starts the model"},
			"409": errorResponse("The request_id is already in use with different content"),
			"204": {Description: "The model started to answer"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone},
	}, s.respondSession))
	route.Post("/agents/sessions/{id}/interrupt", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "interruptSession",
		Summary:     "Interrupt a session",
		Description: "Stops the reply that the agent speaks now. It does not stop a short sound of agreement that the agent " +
			"makes while a user talks. " +
			"A client device cannot call it.",
		DefaultStatus: http.StatusNoContent,
		Responses: map[string]*huma.Response{
			"204": {Description: "The reply stopped, if there was one"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.interruptSession))
	route.Get("/agents/sessions/{id}/commands/{request_id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getSessionCommand",
		Summary:     "Get a command",
		Description: "Returns the receipt of a durable command. It does not accept, run or stop the command. " +
			"Use it to find the outcome of a command after a request with an unknown outcome. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The current receipt of the command"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound},
	}, s.getSessionCommand))
	route.Post("/agents/sessions/{id}/commands/{request_id}/interrupt", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "interruptSessionCommand",
		Summary:     "Interrupt a command",
		Description: "Stops the reply of the command. Other commands do not change. A command that waits to start " +
			"does not start. If you stop a command after it ended, the response is the final receipt. The stop does not undo " +
			"a tool call that already ran. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The final receipt of the command"},
			"503": errorResponse("The router accepted the stop, but the outcome is unknown. The command is not reported as stopped. Send the stop again with the same request_id"),
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound},
	}, s.interruptSessionCommand))
	route.Patch("/agents/sessions/{id}/settings", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "setSessionSettings",
		Summary:     "Change the models of a session",
		Description: "Deprecated: use updateSession. Changes the models and the voice of a running session from " +
			"the next turn. The agent config does not change. If a new model does not route, the request fails " +
			"and nothing changes. A session with episode cards cannot change to a speech-to-speech model " +
			"(400 carded_session_to_native). With the prefix \"custom:\" in voice, the router refuses a name that is not one of your voices. " +
			"Without the prefix, the router passes such a name to the voice library of the provider. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The session with the new models"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.setSessionSettings))
}

type getSessionRequest struct {
	Id string `path:"id" doc:"The ID of the session."`
}

type getSessionResponse struct {
	Body Session
}

type getSessionTokensRequest struct {
	Id string `path:"id" doc:"The ID of the session."`
}

type getSessionTokensResponse struct {
	Body CallTokens
}

type forkSessionRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body *ForkSessionRequest
}

type forkSessionResponse struct {
	Body Session
}

type resumeSessionRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body *ResumeSessionRequest
}

type rewindSessionRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body RewindSessionRequest
}

type saySessionRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body SayRequest
}

type respondSessionRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body RespondRequest
}

type interruptSessionRequest struct {
	Id string `path:"id" doc:"The ID of the session."`
}

type getSessionCommandRequest struct {
	Id        string `path:"id" doc:"The ID of the session."`
	RequestId string `path:"request_id" doc:"The request_id of the command."`
}

type getSessionCommandResponse struct {
	Body CommandReceipt
}

type interruptSessionCommandRequest struct {
	Id        string `path:"id" doc:"The ID of the session."`
	RequestId string `path:"request_id" doc:"The request_id of the command."`
}

type interruptSessionCommandResponse struct {
	Body CommandReceipt
}

type setSessionSettingsRequest struct {
	Id   string `path:"id" doc:"The ID of the session."`
	Body SessionSettingsRequest
}

type setSessionSettingsResponse struct {
	Body Session
}

// ForkSessionRequest Continue a conversation as a new one. Everything the parent was opened with is inherited; anything named here is written over it, which is what makes a fork useful rather than a copy -- the usual reason to fork is to ask the same question of a different model.
type ForkSessionRequest struct {
	Agent           *string                 `json:"agent,omitempty"`
	ConfigId        *string                 `json:"config_id,omitempty"`
	Custom          *map[string]interface{} `json:"custom,omitempty"`
	Description     *string                 `json:"description,omitempty"`
	Incognito       *bool                   `json:"incognito,omitempty" doc:"If true, the router records nothing about the fork. The parent does not change."`
	ToolTimeoutMs   *int                    `json:"tool_timeout_ms,omitempty" doc:"The maximum time that the model waits for the result of a tool that the caller or a worker runs, in milliseconds. The value 0 means 30000. By default, a fork of a running session uses the value of the parent. For a parent that ended, the default is 30000."`
	Messages        *bool                   `json:"messages,omitempty" doc:"If true, the fork gets the history of the parent. If you set response_id, messages must be true." default:"true"`
	ModelOverwrites *ModelOverwrites        `json:"model_overwrites,omitempty" doc:"Settings of the models for the fork. Only a server-side caller can set it." serverside:"true"`
	ProjectId       *string                 `json:"project_id,omitempty" doc:"The project of the fork. If a server-side caller sets it, the router also uses it as the cost tag \"project\", unless the tags of the parent or the agent config set that tag. By default, the fork uses the project of the parent."`
	ResponseId      *string                 `json:"response_id,omitempty" doc:"The ID of the response where the history of the fork stops. If you set it, messages must be true."`
	Title           *string                 `json:"title,omitempty"`
}

func (*ForkSessionRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["tool_timeout_ms"].Format = ""
	schema.Description = "The settings of a fork. They replace the settings of the parent."
	return schema
}

// Validate refuses a project_id that cannot be stored as the session's "project" tag.
func (r *ForkSessionRequest) Validate(context.Context) error {
	if project := value(r.ProjectId); project != "" {
		if err := (routing.Tags{"project": project}).Validate(); err != nil {
			return field.List(field.Invalid("project_id", err.Error(), nil))
		}
	}
	return nil
}

// ResumeSessionRequest What a caller carrying a conversation on says about its tools, over what it ran with.
type ResumeSessionRequest struct {
	ToolTimeoutMs *int           `json:"tool_timeout_ms,omitempty" minimum:"0" doc:"The maximum time that the model waits for the result of a tool that the caller or a worker runs, in milliseconds. The value 0 means 30000. By default, the conversation uses its current value."`
	Tools         *[]SessionTool `json:"tools,omitempty" doc:"The tools of the caller. They replace the tools of the conversation. For a client device, the list must have 64 items or fewer. For a client device, the tools must be 64 KiB or less in total. With an empty list, the model gets no tools of the caller. A running conversation ignores this field. To change its tools, resume it again after it ends. By default, the conversation uses its current tools."`
}

func (*ResumeSessionRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["tool_timeout_ms"].Format = ""
	schema.Description = "The tool settings for a conversation that continues."
	return schema
}

type (
	ModelOverwrites          = schema.ModelOverwrites
	ModelOverwritesThinking  = schema.ModelOverwritesThinking
	ModelOverwritesVerbosity = schema.ModelOverwritesVerbosity
)

const (
	ModelOverwritesThinkingHigh    = schema.ModelOverwritesThinkingHigh
	ModelOverwritesThinkingLow     = schema.ModelOverwritesThinkingLow
	ModelOverwritesThinkingMax     = schema.ModelOverwritesThinkingMax
	ModelOverwritesThinkingMedium  = schema.ModelOverwritesThinkingMedium
	ModelOverwritesThinkingMinimal = schema.ModelOverwritesThinkingMinimal
	ModelOverwritesThinkingNone    = schema.ModelOverwritesThinkingNone

	ModelOverwritesVerbosityHigh   = schema.ModelOverwritesVerbosityHigh
	ModelOverwritesVerbosityLow    = schema.ModelOverwritesVerbosityLow
	ModelOverwritesVerbosityMedium = schema.ModelOverwritesVerbosityMedium
)

// RespondRequest is the RespondRequest schema.
type RespondRequest struct {
	ClientId  *string        `json:"client_id,omitempty" doc:"The install that sent the command. The router writes it as client_id on the message of the person. The router sends the client tool calls of this answer to this install." pattern:"^[A-Za-z0-9_.:-]{1,128}$"`
	RequestId *string        `json:"request_id,omitempty" doc:"A unique ID for each question. The SDKs make it. A retry with the same ID and content starts no new turn. You must set it in a text conversation that is personal and persistent. A session with no Stream Chat conversation ignores it." pattern:"^[A-Za-z0-9_-]{1,128}$"`
	Audio     *AudioSource   `json:"audio,omitempty" doc:"A voice note to answer, as on createResponse. The router transcribes it and answers the speech. If you also set text, the speech follows the text. The request fails before the turn starts if the file is not audio or the audio has no speech. It also fails if the deployment has no transcriber in the region of the agent."`
	Images    *[]ImageSource `json:"images,omitempty" doc:"Photos for the question, as on createResponse. The model sees them only with this question. In a Stream Chat session, with a request_id or with no text, the router shows them on the message of the person."`
	Text      string         `json:"text" doc:"The text to answer, as a message from the user. If you set images or audio, it can be empty."`
}

// RewindSessionRequest is the RewindSessionRequest schema.
type RewindSessionRequest struct {
	ResponseId string `json:"response_id" doc:"The ID of the response to go back to. The router does not change this response. The later responses are marked rewound."`
}

// Resolve refuses a rewind that names no response.
func (r *RewindSessionRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if r.ResponseId == "" {
		return problems(invalid(prefix, "response_id", "must not be empty", nil))
	}
	return nil
}

// SayRequest is the SayRequest schema.
type SayRequest struct {
	Text string `json:"text"`
}

// Resolve refuses words that are none. A minLength would put the rule in the spec, and the
// SDKs generated from it, for what is one rule among those Resolve holds the request to.
func (r *SayRequest) Resolve(_ huma.Context, prefix *huma.PathBuffer) []error {
	if r.Text == "" {
		return problems(invalid(prefix, "text", "must not be empty", nil))
	}
	return nil
}

// SessionSettingsRequest What to change about one running session's models. A field left out is left as it is. The same safe knobs as ModelOverwrites, plus the voice.
type SessionSettingsRequest struct {
	Llm             *string                          `json:"llm,omitempty" doc:"The LLM, as provider/model or a capability shortcut."`
	MaxOutputTokens *int                             `json:"max_output_tokens,omitempty"`
	Sts             *string                          `json:"sts,omitempty" doc:"The speech-to-speech model. If you set it, the session is native and uses no stt, llm or tts, even if the agent config sets them. With an empty string, the session uses stt, llm and tts again."`
	Stt             *string                          `json:"stt,omitempty"`
	Temperature     *float64                         `json:"temperature,omitempty"`
	Thinking        *SessionSettingsRequestThinking  `json:"thinking,omitempty" enum:"none,minimal,low,medium,high,max"`
	Tts             *string                          `json:"tts,omitempty"`
	Verbosity       *SessionSettingsRequestVerbosity `json:"verbosity,omitempty" enum:"low,medium,high"`
	Voice           *string                          `json:"voice,omitempty" doc:"The voice of the agent: the voice ID of a provider, or the ID or name of one of your own voices. Add the prefix \"custom:\" to use only your own voices. A speech-to-speech session uses the voice name of the vendor, for example marin at OpenAI. With an empty string, the session uses the default voice of the provider."`
}

func (*SessionSettingsRequest) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Properties["max_output_tokens"].Format = ""
	schema.Description = "The models and the voice to change in a running session. If you do not set a field, its stored value does not change."
	return schema
}
