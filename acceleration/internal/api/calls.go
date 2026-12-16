package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/callapp"
	apirouting "github.com/GetStream/Vision-Agents/acceleration/internal/api/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/danielgtaylor/huma/v2"
)

// errNoCalls and errNoTranscripts are what the call paths say on a deployment that cannot
// answer them: a call is only remembered if there is somewhere to remember it, and what
// was said lives in Stream Chat rather than here.
var (
	errNoCalls       = notConfigured("calls", "this deployment cannot store calls")
	errNoTranscripts = notConfigured("transcripts", "no Stream app is configured to read transcripts")
	errNoStreamKeys  = notConfigured("stream_keys", "no Stream app is configured to make user tokens")
)

// callNotFound is the error for a call that does not exist or that belongs to another customer.
func callNotFound(id string) APIError {
	return notFound(fmt.Sprintf("the call with ID %q does not exist", quote.Value(id)))
}

// errUserInSharedApp refuses a token for a user a customer cannot vouch for: in a Stream app
// shared with other customers a user id is anyone's, so only one the router minted for this
// customer is.
var errUserInSharedApp = invalidRequest("in a Stream app that other customers share, user_id must be a guest user " +
	"that the router made for you")

// errChannelOfAnother refuses a reader for an agent channel the router stamped for another
// customer.
var errChannelOfAnother = invalidRequest("agent_id refers to the conversation of another customer")

// listenerTokenValidity is how long a browser's token lasts. A call outliving it is a call
// nobody is still on, which is the same bet the Python examples make.
const listenerTokenValidity = time.Hour

const defaultCallType = callapp.DefaultCallType

// listCalls returns the calling customer's calls, newest first.
func (s *Server) listCalls(ctx context.Context, request *listCallsRequest) (*listCallsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	if score := request.MaxReviewScore.ptr(); score != nil && (*score < 1 || *score > 5) {
		return nil, invalidRequest("max_review_score must be 1 or higher and 5 or lower")
	}

	filter := store.CallFilter{
		AgentID:        value(request.AgentId.ptr()),
		SessionID:      value(request.SessionId.ptr()),
		CampaignID:     value(request.CampaignId.ptr()),
		Running:        value(request.Running.ptr()),
		MaxReviewScore: value(request.MaxReviewScore.ptr()),
		Limit:          value(request.Limit.ptr()),
	}
	if request.From.ptr() != nil {
		filter.From = *request.From.ptr()
	}
	if request.To.ptr() != nil {
		filter.To = *request.To.ptr()
	}

	stored, err := s.store.Calls.Select(ctx, customerID, filter)
	if err != nil {
		return nil, err
	}

	listed := make([]Call, 0, len(stored))
	for _, call := range stored {
		listed = append(listed, toCall(call))
	}
	return &listCallsResponse{Body: listed}, nil
}

// getCall returns one call and whatever was made of it afterwards.
func (s *Server) getCall(ctx context.Context, request *getCallRequest) (*getCallResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}

	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}
	rendered := toCall(call)
	s.attachUsed(ctx, customerID, call, &rendered)
	s.attachUsage(ctx, customerID, call, &rendered)
	return &getCallResponse{Body: rendered}, nil
}

// attachUsage totals what the call spent, once there is a total to give. A running call is
// left without one: the sum would be read again on every poll and be wrong by a turn each
// time, and what a conversation cost is a question asked after it, not during.
func (s *Server) attachUsage(ctx context.Context, customerID string, call store.Call, rendered *Call) {
	if call.EndedAt == nil || s.store == nil {
		return
	}

	spent, err := s.store.Calls.Usage(ctx, customerID, call.AgentID, call.SessionID, call.StartedAt, call.EndedAt)
	if err != nil {
		s.logger.Error("could not read what a call spent", "call", call.ID, "error", err)
		return
	}
	rendered.Usage = &CallUsage{
		InputTokens:       spent.InputTokens,
		CachedInputTokens: spent.CachedInputTokens,
		OutputTokens:      spent.OutputTokens,
		CostMicros:        spent.CostMicros,
		Requests:          spent.Requests,
	}
}

// getCallTokens is getSessionTokens under the path it had before tokens moved to the
// session, answering an unknown id as an unknown call as it did.
func (s *Server) getCallTokens(ctx context.Context, request *getCallTokensRequest) (*getCallTokensResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}
	spent, err := s.loadCallTokens(ctx, customerID, call)
	if err != nil {
		return nil, err
	}
	return &getCallTokensResponse{Body: *spent}, nil
}

// sessionSpan is a stored session as one call that ran all of it, which is what its usage and
// tokens are totalled over.
func sessionSpan(row store.AgentSession) store.Call {
	return store.Call{CustomerID: row.CustomerID, SessionID: row.ID, AgentID: row.AgentID,
		StartedAt: row.CreatedAt, EndedAt: row.ClosedAt}
}

// loadCallTokens says what the models of a call, or of a session as its sessionSpan, read and wrote,
// and what their prompts were made of.
func (s *Server) loadCallTokens(ctx context.Context, customerID string, call store.Call) (*CallTokens, error) {
	used, err := s.store.Calls.Tokens(ctx, customerID, call.AgentID, call.SessionID, call.StartedAt, call.EndedAt)
	if err != nil {
		return nil, err
	}

	spent := CallTokens{Models: make([]ModelTokens, 0, len(used))}
	for _, model := range used {
		parts := toInputParts(model.InputParts)
		spent.Models = append(spent.Models, ModelTokens{
			Modality: model.Modality, Provider: model.Provider, Model: model.Model, Label: checksLabelFor(model.Modality),
			InputTokens: model.InputTokens, CachedInputTokens: model.CachedInputTokens,
			OutputTokens: model.OutputTokens, CostMicros: model.CostMicros, Requests: model.Requests,
			InputParts: parts,
		})
		spent.InputTokens += model.InputTokens
		spent.CachedInputTokens += model.CachedInputTokens
		spent.OutputTokens += model.OutputTokens
		spent.CostMicros += model.CostMicros
		spent.Requests += model.Requests
		spent.InputParts.Instructions += parts.Instructions
		spent.InputParts.Messages += parts.Messages
		spent.InputParts.ToolDefinitions += parts.ToolDefinitions
		spent.InputParts.ToolUse += parts.ToolUse
		spent.InputParts.Images += parts.Images
		spent.InputParts.Video += parts.Video
	}
	spent.CostSources = costSources(used)
	return &spent, nil
}

// costSources splits what the models cost by where it came from. A model's prompt cost is
// shared between the parts of its prompt by their tokens, and what is left over, from rows
// recorded without the split, is input.
func costSources(used []store.ModelTokens) []CostSource {
	costs := map[string]int64{}
	for _, model := range used {
		if model.InputTokens+model.OutputTokens == 0 {
			costs[model.Modality] += model.CostMicros
			continue
		}
		costs["output"] += model.OutputCostMicros
		input := model.CostMicros - model.OutputCostMicros
		if model.InputTokens == 0 {
			costs["input"] += input
			continue
		}
		parts := model.InputParts
		left, split, largest, most := input, int64(0), "input", int64(0)
		for _, part := range []struct {
			source string
			tokens int64
		}{
			{"instructions", parts.InstructionTokens}, {"messages", parts.MessageTokens},
			{"tool_definitions", parts.ToolDefinitionTokens}, {"tool_use", parts.ToolUseTokens},
			{"images", parts.ImageTokens}, {"video", parts.VideoTokens},
		} {
			share := input * part.tokens / model.InputTokens
			costs[part.source] += share
			left -= share
			split += part.tokens
			if part.tokens > most {
				largest, most = part.source, part.tokens
			}
		}
		// A prompt split whole leaves only rounding over, which is the largest part's.
		if split < model.InputTokens {
			largest = "input"
		}
		costs[largest] += left
	}

	sources := make([]CostSource, 0, len(costs))
	for source, cost := range costs {
		if cost > 0 {
			sources = append(sources, CostSource{Source: source, CostMicros: cost})
		}
	}
	slices.SortFunc(sources, func(a, b CostSource) int {
		return cmp.Or(cmp.Compare(b.CostMicros, a.CostMicros), cmp.Compare(a.Source, b.Source))
	})
	return sources
}

func toInputParts(stored store.InputParts) InputParts {
	return InputParts{
		Instructions: stored.InstructionTokens, Messages: stored.MessageTokens,
		ToolDefinitions: stored.ToolDefinitionTokens, ToolUse: stored.ToolUseTokens,
		Images: stored.ImageTokens, Video: stored.VideoTokens,
	}
}

// createCallToken mints what a browser needs to join a call and talk to the agent.
//
// The token is signed here rather than fetched, so this makes no network calls, and the
// user is not registered either: the coordinator does that when the browser connects. The
// call type comes from the running session when there is one, because only the session
// knows what it joined as.
func (s *Server) createCallToken(ctx context.Context, request *createCallTokenRequest) (*createCallTokenResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	if s.stream == nil {
		return nil, errNoStreamKeys
	}

	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}

	var wanted CallTokenRequest
	if request.Body != nil {
		wanted = *request.Body
	}
	if failure, refused := refuseReservedUserID("user_id", value(wanted.UserId)); refused {
		return nil, failure
	}
	listener := "listener-" + call.ID
	userID := cmp.Or(value(wanted.UserId), listener)
	userName := value(wanted.UserName)
	if userName == "" {
		userName = userID
	}

	// The token is for the app the agent joined the call in, which the running session
	// knows best and the call row remembers after it.
	callType, pin := defaultCallType, call.StreamAppPK
	if s.sessions != nil {
		if found, running := s.sessions.Get(call.SessionID, OwnerFrom(ctx)); running {
			callType, pin = found.Spec().CallType, found.Spec().StreamApp
		}
	}
	bound, err := s.streamForApp(ctx, customerID, pin, false)
	if failure, refused := callRefusal(err, callElsewhere, callReadOnly); refused {
		return nil, failure
	}
	if err != nil {
		return nil, stack.Wrap(err)
	}
	if userID != listener {
		if err := s.refuseUserOutside(ctx, customerID, bound, userID); err != nil {
			return nil, err
		}
	}

	expiresAt := time.Now().UTC().Add(listenerTokenValidity)
	token, apiKey, err := s.stream.MintUserToken(ctx, bound, requestKeyFrom(ctx), userID, listenerTokenValidity)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	return &createCallTokenResponse{Body: CallToken{ApiKey: apiKey,
		Token:     token,
		UserId:    userID,
		UserName:  userName,
		CallId:    call.CallID,
		CallType:  callType,
		ExpiresAt: expiresAt}}, nil
}

// createChatToken mints what a browser needs to read an agent's conversation.
//
// The transcript is already a Stream Chat channel, so a client that can reach it needs no
// transcript API and sees a reply while it is still being written. Reading it means being
// in it: the reader is added to the channel here, because a token alone opens nothing.
func (s *Server) createChatToken(ctx context.Context, request *createChatTokenRequest) (*createChatTokenResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.stream == nil {
		return nil, errNoStreamKeys
	}
	agentID := strings.TrimSpace(request.Body.AgentId)
	if agentID == "" {
		return nil, invalidRequest("agent_id must not be empty")
	}
	if failure, refused := refuseReservedUserID("agent_id", agentID); refused {
		return nil, failure
	}
	if failure, refused := refuseReservedUserID("user_id", value(request.Body.UserId)); refused {
		return nil, failure
	}

	// Somebody reading a conversation is not the agent, and two readers of the same one are
	// not each other, which is why this is per customer rather than shared.
	reader := "reader-" + customerID
	userID := cmp.Or(value(request.Body.UserId), reader)
	userName := value(request.Body.UserName)
	if userName == "" {
		userName = userID
	}

	bound, err := s.agentStream(ctx, customerID, agentID)
	if failure, refused := callRefusal(err,
		"the conversation of the agent is in a Stream app that the router can no longer use for you",
		"the conversation of the agent is in the shared Stream app of the router, where you can only read data"); refused {
		return nil, failure
	}
	if err != nil {
		return nil, stack.Wrap(err)
	}
	if userID != reader {
		if err := s.refuseUserOutside(ctx, customerID, bound, userID); err != nil {
			return nil, err
		}
	}
	client := bound.Client
	if err := refuseChannelOutside(ctx, client, customerID, agentID); err != nil {
		return nil, err
	}
	if err := conversation.CreateMissingUsers(ctx, client, map[string]getstream.UserRequest{
		agentID: {ID: agentID},
		userID:  {ID: userID, Name: &userName},
	}); err != nil {
		return nil, stack.Wrap(err)
	}

	// The channel is created by whoever holds the conversation, which for an agent nobody
	// has spoken to yet is nobody. Creating it here means a reader can watch it before
	// the first word rather than polling until it exists.
	if _, err := client.Chat().GetOrCreateChannel(ctx, chatlog.ChannelType, agentID,
		&getstream.GetOrCreateChannelRequest{
			Data: &getstream.ChannelInput{
				CreatedByID: &agentID,
				Members:     []getstream.ChannelMemberRequest{{UserID: userID}},
				Custom:      map[string]any{conversation.CustomerField: customerID},
			},
		}); err != nil {
		return nil, stack.Wrap(err)
	}

	// Members in creation data are ignored when the channel already exists.
	// Add the reader explicitly before minting a token for a members-only channel.
	if _, err := client.Chat().UpdateChannel(ctx, chatlog.ChannelType, agentID,
		&getstream.UpdateChannelRequest{AddMembers: []getstream.ChannelMemberRequest{{UserID: userID}}}); err != nil {
		return nil, stack.Wrap(err)
	}

	expiresAt := time.Now().UTC().Add(listenerTokenValidity)
	token, apiKey, err := s.stream.MintUserToken(ctx, bound, requestKeyFrom(ctx), userID, listenerTokenValidity)
	if err != nil {
		return nil, stack.Wrap(err)
	}

	return &createChatTokenResponse{Body: ChatToken{ApiKey: apiKey,
		Token:       token,
		UserId:      userID,
		UserName:    userName,
		ChannelType: chatlog.ChannelType,
		ChannelId:   agentID,
		ExpiresAt:   expiresAt}}, nil
}

// refuseUserOutside refuses a token for userID unless the customer can vouch for it: any id
// in its own Stream app, and only one of its guests in an app it shares with other customers.
func (s *Server) refuseUserOutside(ctx context.Context, customerID string, bound streamapp.Bound, userID string) error {
	if s.ownApp(customerID, bound.Identity.StreamApp) {
		return nil
	}
	if s.store == nil {
		return errUserInSharedApp
	}
	// A guest id the router minted is recorded per customer, so it is nobody else's. One only
	// seen in a guest token is not: the customer signs those for any id it likes.
	guest, err := s.store.Users.GetGuest(ctx, customerID, userID)
	if err != nil || !guest.Minted {
		return errUserInSharedApp
	}
	return nil
}

// refuseChannelOutside refuses an agent channel the router stamped for another customer. It
// only reads, so a refused reader leaves the channel, its members and its users as they were.
func refuseChannelOutside(ctx context.Context, client *getstream.Stream, customerID, channel string) error {
	one, none := 1, 0
	found, err := client.Chat().QueryChannels(ctx, &getstream.QueryChannelsRequest{
		FilterConditions: map[string]any{"cid": chatlog.ChannelType + ":" + channel},
		Limit:            &one,
		MessageLimit:     &none,
	})
	if err != nil {
		return stack.Wrap(err)
	}
	for _, existing := range found.Data.Channels {
		if existing.Channel == nil {
			continue
		}
		// An unstamped channel was written before channels were stamped, as the transcript
		// reader takes it too (chatlog.Reader).
		if stamped, ok := existing.Channel.Custom[conversation.CustomerField]; ok && stamped != customerID {
			return errChannelOfAnother
		}
	}
	return nil
}

// getCallTranscript returns what was said, read back out of the channel it was written to
// while the call was happening.
func (s *Server) getCallTranscript(ctx context.Context, request *getCallTranscriptRequest) (*getCallTranscriptResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}
	if s.stream == nil {
		return nil, errNoTranscripts
	}

	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}

	said, err := s.loadCallTranscript(ctx, customerID, call)
	if errors.Is(err, errNoStream) {
		return nil, errNoTranscripts
	}
	if err != nil {
		return nil, err
	}

	messages := make([]TranscriptMessage, 0, len(said))
	for _, line := range said {
		messages = append(messages, TranscriptMessage{
			Id:          line.ID,
			Speaker:     line.Speaker,
			Name:        optional(line.Name),
			Agent:       &line.Agent,
			Text:        line.Text,
			CreatedAt:   line.At,
			Generating:  &line.Generating,
			TurnId:      optional(line.TurnID),
			Interrupted: &line.Interrupted,
			Purpose:     optional(line.Purpose),
		})
	}
	return &getCallTranscriptResponse{Body: messages}, nil
}

// streamFor is the Stream app a customer's new work is done in. A deployment with no
// Stream app, or no app for this customer, is not an error: it is ok false, and the path
// says what it cannot do.
func (s *Server) streamFor(ctx context.Context, customerID string) (streamapp.Bound, bool, error) {
	return s.stream.OptionalFor(ctx, customerID)
}

// errNoStream is a deployment with no Stream app, or none for the customer.
var errNoStream = errors.New("api: no Stream app is configured for this customer")

// streamForApp is the Stream app work already pinned to one is finished in: the app the
// call or session was made in, wherever its customer acts now. errNoStream says there is no
// Stream at all; streamapp's errors say the pinned app is not one this customer can act in.
func (s *Server) streamForApp(ctx context.Context, customerID string, app int64, reading bool) (streamapp.Bound, error) {
	if s.stream == nil {
		return streamapp.Bound{}, errNoStream
	}
	resolve := s.stream.ForApp
	if reading {
		// Read back, work kept in the router's shared app is reached even once the customer
		// may no longer write there.
		resolve = s.stream.ForAppReading
	}
	bound, err := resolve(ctx, customerID, app)
	if errors.Is(err, streamapp.ErrNoIdentity) {
		return streamapp.Bound{}, errNoStream
	}
	return bound, err
}

// elsewhere reports whether a pinned app is one the customer cannot act in from here:
// moved away from, disconnected, or never theirs.
func elsewhere(err error) bool {
	return errors.Is(err, streamapp.ErrStreamAppMoved) || errors.Is(err, streamapp.ErrStreamAppDisconnected)
}

// callRefusal is what work pinned to an app answers when nothing is to be minted for it: no
// Stream app at all, an app the customer left, or one it may only read there.
func callRefusal(err error, left, readOnly string) (APIError, bool) {
	switch {
	case errors.Is(err, errNoStream):
		return errNoStreamKeys, true
	case elsewhere(err):
		return invalidRequest(left), true
	case errors.Is(err, streamapp.ErrReadOnly):
		return invalidRequest(readOnly), true
	}
	return APIError{}, false
}

// callElsewhere is what a call made in an app the customer no longer acts in answers.
const callElsewhere = "the call is in a Stream app that the router can no longer use for you"

// callReadOnly is what a call made in the router's shared app answers once this customer
// may no longer act there: what was said can be read, and nothing more is minted.
const callReadOnly = "the call is in the shared Stream app of the router, where you can only read data"

// CallTranscript is what was said on the latest call of one of a customer's sessions, as GET
// /v1/agents/calls/{id}/transcript reads it. The campaign dialer, which knows the session a
// call opened, reads an answered call's outcome from it.
func (s *Server) CallTranscript(ctx context.Context, customerID, sessionID string) ([]chatlog.Spoken, error) {
	latest, err := s.store.Calls.Latest(ctx, customerID, []string{sessionID})
	if err != nil {
		return nil, err
	}
	call, ok := latest[sessionID]
	if !ok {
		return nil, stack.Wrap(store.ErrNoCall)
	}
	return s.loadCallTranscript(ctx, customerID, call)
}

// loadCallTranscript is what was said on a call, read in the app the call was made in. A call
// made in an app the customer no longer acts in has nothing readable from here.
func (s *Server) loadCallTranscript(ctx context.Context, customerID string, call store.Call) ([]chatlog.Spoken, error) {
	bound, err := s.streamForApp(ctx, customerID, call.StreamAppPK, true)
	if elsewhere(err) {
		return []chatlog.Spoken{}, nil
	}
	if err != nil {
		return nil, err
	}
	reader := chatlog.NewReaderFromClient(bound.Client)
	said := []chatlog.Spoken{}
	for _, read := range s.transcriptReads(ctx, customerID, call) {
		if said, err = reader.Transcript(ctx, read); err != nil || len(said) > 0 {
			return said, err
		}
	}
	return said, nil
}

// agentStream is the app an agent's channel is in: the one its most recent session was
// made in, or for an agent nobody has spoken to yet, the customer's own.
func (s *Server) agentStream(ctx context.Context, customerID, agentID string) (streamapp.Bound, error) {
	if s.store != nil {
		latest, err := s.store.Sessions.Select(ctx, customerID, store.SessionFilter{AgentID: agentID, Limit: 1})
		if err != nil {
			return streamapp.Bound{}, err
		}
		if len(latest) == 1 {
			return s.streamForApp(ctx, customerID, latest[0].StreamAppPK, false)
		}
	}
	bound, ok, err := s.streamFor(ctx, customerID)
	if err == nil && !ok {
		return streamapp.Bound{}, errNoStream
	}
	return bound, err
}

// transcriptSlack widens a call's window by the time the router's clock and Stream's may
// disagree, so the first and last lines are not lost to a timestamp a moment off.
const transcriptSlack = 2 * time.Second

// transcriptReads is where a call's transcript may have been written, most likely first. A
// call bound to a conversation wrote into that conversation's channel, beside what was
// typed before and after it, so only the call's own window is read. A call whose session
// row is gone, as a deleted session's is while its conversation stays in Stream Chat, wrote
// into the channel a new conversation is named after its session (session.Manager.Create),
// which a call from before calls had ids of their own is named after too; failing that it
// read its agent's channel, as a call from before there were session rows still does. A
// call that just ended is read once the session's writer has caught up.
func (s *Server) transcriptReads(ctx context.Context, customerID string, call store.Call) []chatlog.Read {
	window := chatlog.Read{
		Customer: customerID,
		Agent:    call.AgentID,
		Writer:   call.AgentUserID,
		From:     call.StartedAt.Add(-transcriptSlack),
	}
	if call.EndedAt != nil {
		window.To = call.EndedAt.Add(transcriptSlack)
	}
	channels := []string{conversationChannel(call.ConversationID), call.SessionID, call.ID, call.AgentID}
	if call.SessionID != "" {
		if stored, err := s.storedSession(ctx, customerID, call.SessionID); err == nil {
			channels = []string{transcriptChannel(stored)}
		}
	}
	// A conversation on a channel that is not an agent channel names none to read.
	channels = slices.Compact(slices.DeleteFunc(channels, func(channel string) bool { return channel == "" }))
	reads := make([]chatlog.Read, 0, len(channels))
	for _, channel := range channels {
		read := window
		read.Channel = channel
		reads = append(reads, read)
	}
	return reads
}

// getCallEvents returns what the conversation decided on one call, oldest first.
func (s *Server) getCallEvents(ctx context.Context, request *getCallEventsRequest) (*getCallEventsResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}

	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}

	// A session held in writing has no Stream call, so it has no decisions kept under one.
	var stored []store.CallEvent
	if call.CallID != "" {
		stored, err = s.store.CallEvents.Select(
			ctx, customerID, call.CallID, call.StartedAt, call.EndedAt, value(request.Limit.ptr()))
		if err != nil {
			return nil, err
		}
	}

	decisions := make([]CallEvent, 0, len(stored))
	for _, decided := range stored {
		decisions = append(decisions, CallEvent{
			At:          decided.At,
			Kind:        DecisionKind(decided.Kind),
			Reason:      decided.Reason,
			TurnId:      optional(decided.TurnID),
			Participant: optional(decided.Participant),
			Said:        optional(decided.Said),
			LatencyMs:   decided.LatencyMs,
		})
	}
	return &getCallEventsResponse{Body: decisions}, nil
}

// getCallTimeline returns the call as it unfolded: each exchange with what was said in it
// and what the caller waited for it.
func (s *Server) getCallTimeline(ctx context.Context, request *getCallTimelineRequest) (*getCallTimelineResponse, error) {
	customerID, ok := CustomerFrom(ctx)
	if !ok {
		return nil, errMissingCustomer
	}
	if s.store == nil {
		return nil, errNoCalls
	}

	call, err := s.store.Calls.Get(ctx, customerID, request.Id)
	if err != nil {
		return nil, unknownOr(err, store.ErrNoCall, callNotFound(request.Id))
	}

	turns, err := s.store.Turns.Select(ctx, customerID, call.AgentID, call.StartedAt, call.EndedAt)
	if err != nil {
		return nil, err
	}
	models, err := s.store.Calls.ModelCalls(ctx, customerID, call.AgentID, call.CallID, call.StartedAt, call.EndedAt)
	if err != nil {
		return nil, err
	}
	// The checks, like the transcript, are worth having but not worth failing over. A session
	// held in writing has no Stream call, so it keeps none.
	var checks []store.CallEvent
	if call.CallID != "" {
		checks, err = s.store.CallEvents.SelectFloorChecks(ctx, customerID, call.CallID, call.StartedAt, call.EndedAt)
		if err != nil {
			s.logger.Error("could not read the floor checks for a timeline", "call", call.ID, "error", err)
		}
	}

	// The transcript is worth having but not worth failing over: the timings are the
	// part of this view that only this service holds.
	said, err := s.loadCallTranscript(ctx, customerID, call)
	if err != nil && !errors.Is(err, errNoStream) {
		s.logger.Error("could not read the transcript for a timeline", "call", call.ID, "error", err)
	}

	return &getCallTimelineResponse{Body: buildCallTimeline(turns, said, models, checks)}, nil
}

// buildCallTimeline pairs each exchange with what the caller said and what the agent answered.
//
// The lines are told apart by who wrote them, because their times alone put them in the
// wrong turn. A caller's line is stored when they start talking, so it is older than the
// turn their words started (a staging call: Alice's line at 18:26:10.608, her turn at
// 18:26:11.940). The agent's reply is stored after its turn started. So a turn said the
// agent's lines from its start to the next turn's, and heard the caller's lines since the
// previous turn's reply began, up to its own reply, or its start when it has none.
// Everything heard before one answer is joined, since that answer is to all of it.
func buildCallTimeline(turns []store.Turn, said []chatlog.Spoken, models []store.Request, checks []store.CallEvent) []TimelineEntry {
	modelCalls := make(map[string][]ModelCallTiming)
	for _, request := range models {
		if request.TurnID == "" {
			continue
		}
		modelCalls[request.TurnID] = append(modelCalls[request.TurnID], ModelCallTiming{
			OperationId:  optional(request.OperationID),
			Purpose:      optional(request.Purpose),
			StartedAt:    request.StartedAt,
			Provider:     request.Provider,
			Model:        request.Model,
			TtftMs:       request.LatencyMs,
			DurationMs:   request.DurationMs,
			InputTokens:  &request.InputTokens,
			OutputTokens: &request.OutputTokens,
			Success:      request.Success,
			ErrorCode:    optional(request.ErrorCode),
			ErrorMessage: optional(request.ErrorMessage),
		})
	}
	floorChecks := floorChecksByTurn(turns, checks)
	// A reply talked over is in the transcript as what it was going to say, which is not
	// what the turn said.
	said = slices.DeleteFunc(slices.Clone(said), func(line chatlog.Spoken) bool { return line.Interrupted })
	timeline := make([]TimelineEntry, 0, len(turns))
	var since time.Time
	for index, turn := range turns {
		entry := TimelineEntry{
			TurnId:               turn.TurnID,
			StartedAt:            turn.StartedAt,
			CadenceMs:            turn.CadenceMs,
			DecisionMs:           turn.DecisionMs,
			ModelToFirstTextMs:   turn.ModelToFirstTextMs,
			TextToTtsMs:          turn.TextToTTSMs,
			TtsToAudioMs:         turn.TTSToAudioMs,
			RoundtripMs:          turn.RoundtripMs,
			SttLatencyMs:         turn.STTLatencyMs,
			LlmTtftMs:            turn.LLMTTFTMs,
			TtsTtfbMs:            turn.TTSTTFBMs,
			SpeechEndToAudioMs:   turn.SpeechEndToAudioMs,
			FirstFrameQueuedMs:   turn.FirstFrameQueuedMs,
			FirstAudibleFrameMs:  turn.FirstAudibleFrameMs,
			SpeechEndToAudibleMs: turn.SpeechEndToAudibleMs,
			AudioOutMs:           turn.AudioOutMs,
			Interrupted:          &turn.Interrupted,
		}
		if calls := modelCalls[turn.TurnID]; len(calls) > 0 {
			entry.ModelCalls = &calls
		}
		if checks := floorChecks[turn.TurnID]; len(checks) > 0 {
			entry.FloorChecks = &checks
		}
		if turn.Guardrail != nil {
			entry.Guardrail = toGuardrailCheck(*turn.Guardrail)
		}

		var until time.Time
		if index+1 < len(turns) {
			until = turns[index+1].StartedAt
		}
		reply := spokenBy(within(said, turn.StartedAt, until), true)
		answered := turn.StartedAt
		if len(reply) > 0 {
			answered = reply[0].At
		}
		entry.Heard = optional(joined(spokenBy(within(said, since, answered), false)))
		entry.Said = optional(joined(reply))
		since = answered
		timeline = append(timeline, entry)
	}
	return timeline
}

// floorChecksPerTurn is the most floor-control checks a timeline entry carries, the latest.
const floorChecksPerTurn = 40

// floorChecksByTurn joins a call's floor-control checks to the turns of the same call they are
// about: the turn a check names, when it is one of them, and otherwise, for a check at a pause
// with the floor free, the first that began after it, as one about words the flow controller
// let go of leads to it. A check while the agent talked joins only the reply it names. A turn
// keeps its latest floorChecksPerTurn, oldest first. turns are oldest first, and an agent's
// turns may be of calls that overlap this one.
func floorChecksByTurn(turns []store.Turn, checks []store.CallEvent) map[string][]FloorCheck {
	byID := make(map[string][]store.Turn, len(turns))
	for _, turn := range turns {
		byID[turn.TurnID] = append(byID[turn.TurnID], turn)
	}
	byTurn := map[string][]FloorCheck{}
	for _, check := range checks {
		if check.FloorCheck == nil {
			continue
		}
		ofCall := func(turn store.Turn) bool { return turn.CallID == "" || turn.CallID == check.CallID }
		turn := ""
		for _, named := range byID[check.TurnID] {
			if check.TurnID != "" && ofCall(named) {
				turn = named.TurnID
				break
			}
		}
		if turn == "" && check.FloorCheck.Kind == store.FloorCheckPause {
			for _, next := range turns {
				if ofCall(next) && !next.StartedAt.Before(check.At) {
					turn = next.TurnID
					break
				}
			}
		}
		if turn != "" {
			byTurn[turn] = append(byTurn[turn], toFloorCheck(*check.FloorCheck))
		}
	}
	for turn, joined := range byTurn {
		slices.SortStableFunc(joined, func(a, b FloorCheck) int { return a.At.Compare(b.At) })
		byTurn[turn] = joined[max(0, len(joined)-floorChecksPerTurn):]
	}
	return byTurn
}

// toGuardrailCheck renders a guardrail's check of a turn for the wire, as a timeline entry
// and a turn frame say it. A decision model's check is named by its label rather than its
// model: the turn frame reaches end users, and the stored row keeps the model for support.
func toGuardrailCheck(check store.GuardrailCheck) *GuardrailCheck {
	rendered := &GuardrailCheck{
		Kind:        check.Kind,
		Model:       optional(check.Model),
		Probability: check.Probability,
		Threshold:   check.Threshold,
		Allowed:     check.Allowed,
		LatencyMs:   check.LatencyMs,
		Mode:        check.Mode,
	}
	if label := checksLabelFor(check.Kind); label != "" {
		rendered.Model, rendered.Label = nil, &label
	}
	if check.HeldMs > 0 {
		rendered.HeldMs = &check.HeldMs
	}
	if check.Failed {
		rendered.Failed = &check.Failed
	}
	return rendered
}

// toFloorChecks renders floor-control checks for the wire.
func toFloorChecks(checks []store.FloorCheck) []FloorCheck {
	out := make([]FloorCheck, 0, len(checks))
	for _, check := range checks {
		out = append(out, toFloorCheck(check))
	}
	return out
}

// toFloorCheck renders one floor-control check for the wire, as a timeline entry and a turn
// frame say it.
func toFloorCheck(check store.FloorCheck) FloorCheck {
	rendered := FloorCheck{
		At:       check.At,
		Kind:     FloorCheckKind(check.Kind),
		PausedMs: check.PausedMs,
		Ruling: FloorRuling{
			Disposition: check.Ruling.Disposition,
			Floor:       check.Ruling.Floor,
			Tool:        optional(check.Ruling.Tool),
		},
		Acted:     check.Acted,
		LatencyMs: check.LatencyMs,
		Point:     optional(check.Point),
	}
	if check.Ruling.Cannot {
		rendered.Ruling.Cannot = &check.Ruling.Cannot
	}
	if len(check.Options) > 0 {
		options := make([]FloorOption, 0, len(check.Options))
		for _, option := range check.Options {
			options = append(options, FloorOption{Option: option.Option, Probability: option.Probability})
		}
		rendered.Options = &options
	}
	return rendered
}

// spokenBy keeps the agent's lines, or everybody else's.
func spokenBy(lines []chatlog.Spoken, agent bool) []chatlog.Spoken {
	var kept []chatlog.Spoken
	for _, line := range lines {
		if line.Agent == agent {
			kept = append(kept, line)
		}
	}
	return kept
}

// joined is the lines' text as one, in the order they were stored.
func joined(lines []chatlog.Spoken) string {
	texts := make([]string, 0, len(lines))
	for _, line := range lines {
		texts = append(texts, line.Text)
	}
	return strings.Join(texts, " ")
}

// within returns the lines stored in a half-open window. A zero end is the rest of them.
func within(said []chatlog.Spoken, from, until time.Time) []chatlog.Spoken {
	var inside []chatlog.Spoken
	for _, line := range said {
		if line.At.Before(from) {
			continue
		}
		if !until.IsZero() && !line.At.Before(until) {
			break
		}
		inside = append(inside, line)
	}
	return inside
}

// toCall renders a call for the wire.
func toCall(call store.Call) Call {
	rendered := Call{
		Id:        call.ID,
		CallId:    call.CallID,
		AgentId:   call.AgentID,
		Direction: CallDirection(call.Direction),
		StartedAt: call.StartedAt,
		EndedAt:   call.EndedAt,
	}
	rendered.SessionId = optional(call.SessionID)
	rendered.Region = optional(call.Region)
	rendered.CampaignId = optional(call.CampaignID)
	rendered.ContactId = optional(call.ContactID)
	rendered.FromNumber = optional(call.FromNumber)
	rendered.ToNumber = optional(call.ToNumber)
	rendered.Stt = optional(call.STT)
	rendered.Tts = optional(call.TTS)
	rendered.Sts = optional(call.STS)
	rendered.Llm = optional(call.LLM)
	rendered.Subagent = optional(call.Subagent)
	rendered.Voice = optional(call.Voice)
	mode := SessionModeCascade
	if call.STS != "" {
		mode = SessionModeNative
	}
	rendered.Mode = &mode
	rendered.Instructions = optional(call.Instructions)
	rendered.Summary = optional(call.Summary)
	rendered.ReviewNotes = optional(call.ReviewNotes)
	rendered.ReviewScore = call.ReviewScore
	if len(call.Skills) > 0 {
		skills := call.Skills
		rendered.Skills = &skills
	}
	if len(call.Tags) > 0 {
		tags := call.Tags
		rendered.Tags = &tags
	}
	return rendered
}

// attachUsed fills in the provider/models routing picked, which a shortcut does not name.
//
// A live session knows the current selection before any request row has been written. A
// finished call has only the request rows, and those also cover a live call after the
// first turn. Failover can leave more than one model per modality; the one that still
// satisfies the target is the one shown.
func (s *Server) attachUsed(ctx context.Context, customerID string, call store.Call, rendered *Call) {
	if s.sessions != nil && call.EndedAt == nil {
		if found, ok := s.sessions.Get(call.SessionID, OwnerFrom(ctx)); ok {
			// The row is written off the request path, so what a running session is on
			// now is read from it rather than from a row a swap may not have reached yet.
			spec := found.Spec()
			rendered.Stt = optional(spec.STTTarget)
			rendered.Tts = optional(spec.TTSTarget)
			rendered.Llm = optional(spec.LLMTarget)
			rendered.Sts = optional(spec.STSTarget)
			rendered.Subagent = optional(spec.SubagentTarget)
			asked, voiceUsed := found.Voice()
			rendered.Voice = optional(asked)
			rendered.VoiceUsed = optional(voiceUsed)
			mode := SessionMode(found.Mode())
			rendered.Mode = &mode
			stt, llm, tts, subagent := found.Resolved()
			rendered.SttUsed = optional(stt)
			rendered.LlmUsed = optional(llm)
			rendered.TtsUsed = optional(tts)
			rendered.SubagentUsed = optional(subagent)
			rendered.StsUsed = optional(found.Speech())
		}
	}

	if filledUsed(rendered) || s.store == nil {
		return
	}

	used, err := s.store.Calls.UsedModels(ctx, customerID, call.AgentID, call.StartedAt, call.EndedAt)
	if err != nil {
		s.logger.Error("could not read the models a call used", "call", call.ID, "error", err)
		return
	}

	if value(rendered.Sts) != "" {
		rendered.StsUsed = firstUsed(rendered.StsUsed, matchUsed(value(rendered.Sts), usedModelNames(used, "sts"), s.candidateNames(ctx, routing.STS, value(rendered.Sts))))
	} else {
		rendered.SttUsed = firstUsed(rendered.SttUsed, matchUsed(value(rendered.Stt), usedModelNames(used, "stt"), s.candidateNames(ctx, routing.STT, value(rendered.Stt))))
		rendered.TtsUsed = firstUsed(rendered.TtsUsed, matchUsed(value(rendered.Tts), usedModelNames(used, "tts"), s.candidateNames(ctx, routing.TTS, value(rendered.Tts))))
		rendered.LlmUsed = firstUsed(rendered.LlmUsed, matchUsed(value(rendered.Llm), usedModelNames(used, "llm"), s.candidateNames(ctx, routing.LLM, value(rendered.Llm))))
	}
	rendered.SubagentUsed = firstUsed(rendered.SubagentUsed, matchUsed(value(rendered.Subagent), usedModelNames(used, "llm"), s.candidateNames(ctx, routing.LLM, value(rendered.Subagent))))
}

func filledUsed(call *Call) bool {
	if value(call.Sts) != "" {
		return call.StsUsed != nil && (value(call.Subagent) == "" || call.SubagentUsed != nil)
	}
	return call.SttUsed != nil && call.TtsUsed != nil && call.LlmUsed != nil && call.SubagentUsed != nil
}

func firstUsed(existing *string, used string) *string {
	if existing != nil {
		return existing
	}
	return optional(used)
}

func usedModelNames(used []store.UsedModel, modality string) []string {
	var names []string
	for _, model := range used {
		if model.Modality == modality {
			names = append(names, model.Provider+"/"+model.Model)
		}
	}
	return names
}

// matchUsed picks which of the used provider/models served a target. used is most-recent
// first. candidates are the names that target can resolve to; when they are known only a
// used model that is still a candidate is returned, which is how the voice model and the
// subagent are told apart when both wrote llm rows.
func matchUsed(asked string, used []string, candidates []string) string {
	if asked == "" || len(used) == 0 {
		return ""
	}
	if len(candidates) > 0 {
		allowed := make(map[string]struct{}, len(candidates))
		for _, name := range candidates {
			allowed[name] = struct{}{}
		}
		for _, name := range used {
			if _, ok := allowed[name]; ok {
				return name
			}
		}
		return ""
	}
	for _, name := range used {
		if name == asked {
			return name
		}
	}
	if strings.Contains(asked, "/") {
		return ""
	}
	return used[0]
}

func (s *Server) candidateNames(ctx context.Context, modality routing.Modality, target string) []string {
	if target == "" {
		return nil
	}
	router, ok := s.routers[modality]
	if !ok {
		return nil
	}
	candidates, err := router.Resolve(ctx, target, nil)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		names = append(names, candidate.Config.Name())
	}
	return names
}

// registerCalls declares the operations served in calls.go.
func (s *Server) registerCalls(route *apirouting.Router) {
	route.Get("/agents/calls", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "listCalls",
		Summary:     "List the calls",
		Description: "Lists your calls. The newest call is first. The router records a call when it starts and again " +
			"when it ends, so the list also has the calls that run now. An incognito session has no calls. " +
			"A client device cannot call it.",
		// Declared rather than read off the input, so the default is documented without
		// being filled in: the handler tells a parameter left out from one sent.
		Parameters: []*huma.Param{
			{Name: "running", In: "query", Description: "If true, the list has only the calls that did not end.", Schema: &huma.Schema{Type: huma.TypeBoolean, Default: false}},
			{Name: "limit", In: "query", Schema: &huma.Schema{Type: huma.TypeInteger, Default: 50}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "Your calls. The newest call is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.listCalls))
	route.Get("/agents/calls/{id}", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCall",
		Summary:     "Get a call",
		Description: "Returns the call with the models that it used. A call that ended also has its usage. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The call"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCall))
	route.Get("/agents/calls/{id}/tokens", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCallTokens",
		Summary:     "Get the tokens of a call",
		Description: "Deprecated: use getSessionTokens (GET /v1/agents/sessions/{id}/tokens). " +
			"Returns the tokens that the models of the call used, and the parts of their prompts. " +
			"If the call does not exist, the response is a 404. A client device cannot call it.",
		Deprecated: true,
		Responses: map[string]*huma.Response{
			"200": {Description: "The tokens of the call"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCallTokens))
	route.Get("/agents/calls/{id}/transcript", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCallTranscript",
		Summary:     "Get the transcript of a call",
		Description: "Returns what was said on the call. The router reads it from the Stream Chat channel of the " +
			"conversation. For a call in a Stream app that the router can no longer use for you, the list is empty. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The messages. The oldest message is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCallTranscript))
	route.Get("/agents/calls/{id}/timeline", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCallTimeline",
		Summary:     "Get the timeline of a call",
		Description: "Returns each turn of the call with what was said and its latencies: the time to the start " +
			"of the answer, the speech time of the agent, and whether the caller talked over the answer. " +
			"The router stores the turns for one hour. GET /v1/turns/stats has their percentiles. " +
			"A floor check made while the agent talked is in the turn of the reply that the agent said. " +
			"A floor check made with the floor free is in the turn that it selects. " +
			"If it selects none, it is in the first turn that started after it. " +
			"The router drops the ruling of a floor check about words that changed, and its acted is false. " +
			"While the agent talks, the router also drops a ruling on only the echo of the agent or a quiet sound. " +
			"Then acted is false, and the agent continues to talk. " +
			"The options of a floor check are absent if the server of the model does not send the probabilities. " +
			"A model request that ends with cancelled is not a failure of the provider, and its tokens are billed. " +
			"A superseded flow decision and the slower attempt of a hedged request also end with cancelled. " +
			"If the first attempt of a hedged request sent no output before the other attempt answered, it ends with timeout. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The turns. The oldest turn is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCallTimeline))
	route.Get("/agents/calls/{id}/events", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "getCallEvents",
		Summary:     "List the decisions of a call",
		Description: "Lists the decisions of the conversation on the call, with their reasons. For example, a " +
			"decision has the reason why the agent waited, ignored speech or stopped a reply. The router stores the " +
			"decisions for one hour. A client device cannot call it.",
		// Declared rather than read off the input, so the default is documented without
		// being filled in: the handler tells a parameter left out from one sent.
		Parameters: []*huma.Param{
			{Name: "limit", In: "query", Description: "The maximum number of decisions. The oldest decisions are first. The router stores 10000 decisions or fewer for each call.", Schema: &huma.Schema{Type: huma.TypeInteger, Minimum: bound(1), Maximum: bound(10_000), Default: 1000}},
		},
		Responses: map[string]*huma.Response{
			"200": {Description: "The decisions. The oldest decision is first"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.getCallEvents))
	route.Post("/agents/calls/{id}/token", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createCallToken",
		Summary:     "Create a call token",
		Description: "Creates a Stream user token, so a person can join the call from a browser and talk to " +
			"the agent. The token expires after one hour. A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The token and the Stream call to join"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, s.createCallToken))
	route.Post("/agents/chat-token", apirouting.LegacyHumaController(huma.Operation{
		OperationID: "createChatToken",
		Summary:     "Create a chat token",
		Description: "Creates a Stream user token, so a browser can read the conversation of the agent in the " +
			"Stream Chat channel agent:{agent_id}. If the channel does not exist, the router creates it. " +
			"The router adds the user to the channel as a member. The token expires after one hour. " +
			"A client device cannot call it.",
		Responses: map[string]*huma.Response{
			"200": {Description: "The token and the channel to read"},
		},
		Errors: []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden},
	}, s.createChatToken))
}

type listCallsRequest struct {
	AgentId        optionalParam[string]    `query:"agent_id" doc:"Only the calls of this agent."`
	SessionId      optionalParam[string]    `query:"session_id" doc:"Only the calls of this session. A session starts a new call each time voice starts or stops."`
	CampaignId     optionalParam[string]    `query:"campaign_id" doc:"Only the calls of this campaign."`
	Running        optionalParam[bool]      `query:"running" doc:"If true, the list has only the calls that did not end."`
	From           optionalParam[time.Time] `query:"from" doc:"Only the calls that started at this time or later."`
	To             optionalParam[time.Time] `query:"to" doc:"Only the calls that started before this time."`
	MaxReviewScore optionalParam[int]       `query:"max_review_score" doc:"Only the reviewed calls with a review_score of this value or lower. It must be 1 or higher and 5 or lower."`
	Limit          optionalParam[int]       `query:"limit"`
}

type listCallsResponse struct {
	Body []Call `nullable:"false"`
}

type getCallRequest struct {
	Id string `path:"id" doc:"The ID of the call."`
}

type getCallResponse struct {
	Body Call
}

type getCallTokensRequest struct {
	Id string `path:"id" doc:"The ID of the call."`
}

type getCallTokensResponse struct {
	Body CallTokens
}

type getCallTranscriptRequest struct {
	Id string `path:"id" doc:"The ID of the call."`
}

type getCallTranscriptResponse struct {
	Body []TranscriptMessage `nullable:"false"`
}

type getCallTimelineRequest struct {
	Id string `path:"id" doc:"The ID of the call."`
}

type getCallTimelineResponse struct {
	Body []TimelineEntry `nullable:"false"`
}

type getCallEventsRequest struct {
	Id    string             `path:"id" doc:"The ID of the call."`
	Limit optionalParam[int] `query:"limit" doc:"The maximum number of decisions. The oldest decisions are first. The router stores 10000 decisions or fewer for each call." minimum:"1" maximum:"10000"`
}

type getCallEventsResponse struct {
	Body []CallEvent `nullable:"false"`
}

type createCallTokenRequest struct {
	Id   string `path:"id" doc:"The ID of the call."`
	Body *CallTokenRequest
}

type createCallTokenResponse struct {
	Body CallToken
}

type createChatTokenRequest struct {
	Body ChatTokenRequest
}

type createChatTokenResponse struct {
	Body ChatToken
}

// CallDirection is the CallDirection schema.
type CallDirection string

// Defines values for CallDirection.
const (
	Inbound  CallDirection = "inbound"
	Outbound CallDirection = "outbound"
)

// Valid indicates whether the value is a known member of the CallDirection enum.
func (e CallDirection) Valid() bool {
	switch e {
	case Inbound:
		return true
	case Outbound:
		return true
	default:
		return false
	}
}

// CallToken is the CallToken schema.
type CallToken struct {
	ApiKey    string    `json:"api_key" doc:"The API key of the Stream app that has the call. The browser SDK uses it to join the call."`
	CallId    string    `json:"call_id" doc:"The ID of the Stream call to join. It is different from the id of the call record."`
	CallType  string    `json:"call_type"`
	ExpiresAt time.Time `json:"expires_at"`
	Token     string    `json:"token"`
	UserId    string    `json:"user_id"`
	UserName  string    `json:"user_name"`
}

// CallTokenRequest is the CallTokenRequest schema.
type CallTokenRequest struct {
	UserId   *string `json:"user_id,omitempty" doc:"The user ID of the browser in the call. Defaults to \"listener-\" and the ID of the call. In a Stream app that other customers share, it must be a guest user that the router made for you."`
	UserName *string `json:"user_name,omitempty" doc:"The name that the other participants see. Defaults to user_id."`
}

type CallUsage = schema.CallUsage

// CallTokens What a call's models read and wrote, summed over every request, with what their prompts were made of.
type CallTokens struct {
	CachedInputTokens int64         `json:"cached_input_tokens" doc:"The input tokens that the providers read from their cache."`
	CostMicros        int64         `json:"cost_micros" doc:"The cost in millionths of a dollar, from the configured prices of the providers."`
	CostSources       []CostSource  `json:"cost_sources" nullable:"false" doc:"The sources of the cost. The most expensive source is first. A source with no cost is not in the list."`
	InputParts        InputParts    `json:"input_parts"`
	InputTokens       int64         `json:"input_tokens" doc:"All input tokens of the models, with the cached input tokens."`
	Models            []ModelTokens `json:"models" nullable:"false" doc:"The models that the call used. The model with the most tokens is first. A model that the provider bills by audio or by characters has 0 tokens."`
	OutputTokens      int64         `json:"output_tokens" doc:"All output tokens of the models, with the reasoning tokens."`
	Requests          int64         `json:"requests" doc:"The number of requests to the models."`
}

func (*CallTokens) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tokens that the models of a call or a session used, with the parts of their prompts."
	return schema
}

// InputParts What prompts were made of, in tokens. Estimated from each request and scaled to what the provider counted, so the parts sum to the input tokens and only the split between them is a guess. Requests recorded before the split was kept read zero throughout.
type InputParts struct {
	Images          int64 `json:"images" doc:"Images, attached or returned by a tool."`
	Instructions    int64 `json:"instructions" doc:"The system prompt: the instructions, skills and connector guidance of the agent."`
	Messages        int64 `json:"messages" doc:"The messages of the conversation, from both sides."`
	ToolDefinitions int64 `json:"tool_definitions" doc:"The tools that the model got: their names, descriptions and schemas."`
	ToolUse         int64 `json:"tool_use" doc:"The tool calls of the model and their results."`
	Video           int64 `json:"video" doc:"Video frames, from the camera of the call or an attached video."`
}

func (*InputParts) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The parts of the prompts, in tokens. The router estimates the parts of each request and scales them to the input tokens that the provider counted. The parts are an estimate, but their sum is equal to the input tokens. A request with no recorded parts has 0 for each part."
	return schema
}

// CostSource One place a call's cost came from.
type CostSource struct {
	Source     string `json:"source" doc:"The source of the cost. For a model with tokens, it is a part of the prompt (\"instructions\", \"messages\", \"tool_definitions\", \"tool_use\", \"images\" or \"video\"), \"output\" for the output tokens, or \"input\" for input tokens with no recorded parts. For a model with no tokens, it is the modality of the model, for example \"stt\", \"tts\" or \"search\"."`
	CostMicros int64  `json:"cost_micros" doc:"The cost in millionths of a dollar. Each part of the prompt gets a share of the prompt cost by its number of tokens."`
}

func (*CostSource) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "A source of the cost of a call."
	return schema
}

// ModelTokens What one model read and wrote over a call.
type ModelTokens struct {
	CachedInputTokens int64      `json:"cached_input_tokens"`
	CostMicros        int64      `json:"cost_micros"`
	InputParts        InputParts `json:"input_parts"`
	InputTokens       int64      `json:"input_tokens"`
	Label             string     `json:"label,omitempty" doc:"The name to show in place of provider and model. Only the model that the router selects for its own checks has it: guardrails, the prompt injection screen and turn-taking."`
	Modality          string     `json:"modality" doc:"The modality of the model, for example \"llm\" for a language model or \"sts\" for a speech-to-speech model."`
	Model             string     `json:"model"`
	OutputTokens      int64      `json:"output_tokens"`
	Provider          string     `json:"provider"`
	Requests          int64      `json:"requests"`
}

// checksLabel names the decision model's work in a session's costs. It runs the guardrails,
// the prompt injection screen and the flow controller's rulings, which the customer did not
// pick a model for, and its rows do not say which of them each one was.
const checksLabel = "Guardrail and turn-taking checks"

// checksLabelFor is checksLabel for the decision model's work, and empty for any other
// modality, whose model the customer chose.
func checksLabelFor(modality string) string {
	if modality == string(routing.DecisionModel) {
		return checksLabel
	}
	return ""
}

func (*ModelTokens) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "The tokens that one model used on a call."
	return schema
}

// ChatToken is the ChatToken schema.
type ChatToken struct {
	ApiKey      string    `json:"api_key" doc:"The API key of the Stream app that has the channel. The browser SDK uses it to connect."`
	ChannelId   string    `json:"channel_id" doc:"The ID of the channel of the conversation. It is the same as agent_id."`
	ChannelType string    `json:"channel_type" doc:"The type of the channel. It is always \"agent\"."`
	ExpiresAt   time.Time `json:"expires_at"`
	Token       string    `json:"token"`
	UserId      string    `json:"user_id"`
	UserName    string    `json:"user_name"`
}

// ChatTokenRequest is the ChatTokenRequest schema.
type ChatTokenRequest struct {
	AgentId  string  `json:"agent_id" doc:"The agent ID of the session. The conversation is in the channel with this ID."`
	UserId   *string `json:"user_id,omitempty" doc:"The user ID of the reader. By default, all your readers use one reader user. In a Stream app that other customers share, it must be a guest user that the router made for you."`
	UserName *string `json:"user_name,omitempty" doc:"The name of the reader on its messages. Defaults to user_id."`
}

// DecisionKind What a conversation decided. Asking puts a settled turn to the flow controller; waiting leaves it because the caller has not finished; ignoring drops speech meant for somebody else; answering replies to it; queueing holds it until the agent has stopped talking; interrupting abandons the reply being spoken and shortening ends it early; a backchannel is a listening noise that never reaches the model; superseding drops a ruling about words that have since changed; compacting replaces old history with a summary; delegating hands work to the subagent and settling is that work coming back, answered or not.
type DecisionKind string

// Defines values for DecisionKind.
const (
	DecisionKindAnswer      DecisionKind = "answer"
	DecisionKindAsk         DecisionKind = "ask"
	DecisionKindBackchannel DecisionKind = "backchannel"
	DecisionKindCompact     DecisionKind = "compact"
	DecisionKindDelegate    DecisionKind = "delegate"
	DecisionKindFail        DecisionKind = "fail"
	DecisionKindIgnore      DecisionKind = "ignore"
	DecisionKindInterrupt   DecisionKind = "interrupt"
	DecisionKindQueue       DecisionKind = "queue"
	DecisionKindSettle      DecisionKind = "settle"
	DecisionKindShorten     DecisionKind = "shorten"
	DecisionKindSupersede   DecisionKind = "supersede"
	DecisionKindWait        DecisionKind = "wait"
)

// Valid indicates whether the value is a known member of the DecisionKind enum.
func (e DecisionKind) Valid() bool {
	switch e {
	case DecisionKindAnswer:
		return true
	case DecisionKindAsk:
		return true
	case DecisionKindBackchannel:
		return true
	case DecisionKindCompact:
		return true
	case DecisionKindDelegate:
		return true
	case DecisionKindFail:
		return true
	case DecisionKindIgnore:
		return true
	case DecisionKindInterrupt:
		return true
	case DecisionKindQueue:
		return true
	case DecisionKindSettle:
		return true
	case DecisionKindShorten:
		return true
	case DecisionKindSupersede:
		return true
	case DecisionKindWait:
		return true
	default:
		return false
	}
}

func (DecisionKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "DecisionKind", "A decision of the conversation. "+
		"With ask, the router sends a complete turn to the flow controller. "+
		"With wait, the router does not answer the turn yet, because the caller did not finish. "+
		"With ignore, the router drops speech that is not for the agent. "+
		"With answer, the agent replies to the turn. "+
		"With queue, the router holds the turn until the agent stops talking. "+
		"With interrupt, the agent stops the reply that it says now. "+
		"With shorten, the agent ends the reply early. "+
		"With backchannel, the agent makes a short listening sound. "+
		"With supersede, the router drops a decision about words that changed. "+
		"With compact, the router replaces old history with a summary. "+
		"With delegate, the agent gives work to the subagent. "+
		"With settle, the work of the subagent comes back, with or without an answer. "+
		"With fail, the router cannot make the decision.", "ask", "wait", "ignore", "answer", "queue", "interrupt", "shorten", "backchannel", "supersede", "compact", "delegate", "settle", "fail")
}

// FloorCheckKind What a chorus-asr floor-control check asked: pause, with the floor free, whether the caller has finished; over_agent, while the agent was talking, whether the caller stops or shortens it, at a pause or while they talked on.
type FloorCheckKind string

// Defines values for FloorCheckKind.
const (
	FloorCheckKindOverAgent FloorCheckKind = "over_agent"
	FloorCheckKindPause     FloorCheckKind = "pause"
)

// Valid indicates whether the value is a known member of the FloorCheckKind enum.
func (e FloorCheckKind) Valid() bool {
	switch e {
	case FloorCheckKindOverAgent:
		return true
	case FloorCheckKindPause:
		return true
	default:
		return false
	}
}

func (FloorCheckKind) Schema(registry huma.Registry) *huma.Schema {
	return namedEnum(registry, "FloorCheckKind", "The decision that a chorus-asr floor-control check must make. "+
		"With pause, the floor is free, and the check finds whether the caller finished. "+
		"With over_agent, the agent talks, and the check finds whether the caller makes the agent stop or shorten "+
		"its reply, at a pause or while the caller talks.", "pause", "over_agent")
}

// GuardrailCheck is the GuardrailCheck schema.
type GuardrailCheck struct {
	Allowed     bool     `json:"allowed" doc:"If true, the agent answered the turn. It is true for a check that failed, because the agent then answers the turn."`
	Failed      *bool    `json:"failed,omitempty" doc:"If true, the check failed, because the model or the webhook failed or was too slow. The agent answered the turn. A failed check has no probability."`
	HeldMs      *float64 `json:"held_ms,omitempty" doc:"The time that a reply of the model waited for the result of a parallel check. It is absent if the reply did not wait, and in blocking mode."`
	Kind        string   `json:"kind" enum:"decision_model,llm,webhook" doc:"The type of the check, from the type of guardrail.md."`
	Label       *string  `json:"label,omitempty" doc:"The name of the check to show in place of its model. Only a decision_model check has it."`
	LatencyMs   float64  `json:"latency_ms" doc:"The duration of the check, from the request to the result or the failure."`
	Mode        string   `json:"mode" enum:"parallel,blocking" doc:"When the check ran. With parallel, the check ran at the same time as the model. With blocking, the check ran before the request to the model."`
	Model       *string  `json:"model,omitempty" doc:"The model that made the check, as provider/model. It is absent for a webhook, for a decision_model check and for a check that failed. A decision_model check has label instead."`
	Probability *float64 `json:"probability,omitempty" minimum:"0" maximum:"1" doc:"The probability, from the model, that the turn is against the policy. It is absent for a webhook and for a check that failed."`
	Threshold   *float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" doc:"The threshold of guardrail.md. If the probability is equal to or higher than the threshold, the guardrail refuses the turn. It is absent for a webhook."`
}

// FloorCheck is the FloorCheck schema.
type FloorCheck struct {
	Acted     bool           `json:"acted" doc:"If true, the router acted on the ruling. With the floor free, the turn of the caller ended on this check. While the agent talked, the router sent a stop or a shorten to the agent, or the turn ended on the check. True does not mean that the agent stopped: a shorten only ends its reply early. It is false for a ruling to continue or a ruling that the router dropped."`
	At        time.Time      `json:"at" doc:"The time of the check."`
	Kind      FloorCheckKind `json:"kind"`
	LatencyMs float64        `json:"latency_ms" doc:"The round-trip time to the server of the stream/chorus-asr model."`
	Options   *[]FloorOption `json:"options,omitempty" doc:"The probability of each answer, in the order that the model got them. At a pause, the first answers are respond, wait, clarify and ignore. Over the agent, they are stop, shorten, continue and ignore. Then come cannot and the tools of the agent, each only with a probability of 0.01 or higher."`
	PausedMs  *float64       `json:"paused_ms,omitempty" doc:"The time from the start of the pause of the caller to the check. It is absent for a check while the caller talked over the agent."`
	Point     *string        `json:"point,omitempty" doc:"The setting of the model that decides the end of the turn at this check, for example preset:<name> for a preset of the model, or max_wait_ms:<n> for the setting that floor_control.max_wait_ms selected. It is absent for a check over the agent."`
	Ruling    FloorRuling    `json:"ruling"`
}

// FloorOption is the FloorOption schema.
type FloorOption struct {
	Option      string  `json:"option"`
	Probability float64 `json:"probability"`
}

// FloorRuling What the model ruled the agent do once the turn has ended.
type FloorRuling struct {
	Cannot      *bool   `json:"cannot,omitempty" doc:"If true, the caller wants something that no tool of the agent can do."`
	Disposition string  `json:"disposition" doc:"What the agent does with the turn. Available values: \"respond\", \"wait\", \"clarify\", \"ignore\"."`
	Floor       string  `json:"floor" doc:"Over the agent: \"stop\", \"shorten\" or \"continue\". At a pause: who has the floor after the turn ends."`
	Tool        *string `json:"tool,omitempty" doc:"The tool that the caller wants."`
}

// ModelCallTiming is the ModelCallTiming schema.
type ModelCallTiming struct {
	DurationMs   *float64  `json:"duration_ms,omitempty" doc:"The time from the request to the complete response or to the failure."`
	ErrorCode    *string   `json:"error_code,omitempty" doc:"The reason that the request did not complete. It is absent if success is true. With cancelled, the router stopped the request before its end, for example after a barge-in. With timeout, the request did not complete within its time limit. With key_refused, the vendor refused the key of the app (BYOK). The router then used its own instance of the model. With refused, the prompt injection screen refused the response."`
	ErrorMessage *string   `json:"error_message,omitempty" doc:"The text of the failure. It is absent if success is true. For a provider that answered with an error, it is the start of the response body. The router removes bearer tokens, API keys, authorization headers and URL credentials, and cuts a long text. It is absent for a failure with no text and for old requests."`
	InputTokens  *int64    `json:"input_tokens,omitempty"`
	Model        string    `json:"model"`
	OperationId  *string   `json:"operation_id,omitempty" doc:"The response ID of the operation. Retries can have the same ID."`
	OutputTokens *int64    `json:"output_tokens,omitempty"`
	Provider     string    `json:"provider"`
	Purpose      *string   `json:"purpose,omitempty" doc:"The purpose of the request, for example \"reply\", \"flow\" or \"subagent\"."`
	StartedAt    time.Time `json:"started_at"`
	Success      bool      `json:"success"`
	TtftMs       *float64  `json:"ttft_ms,omitempty" doc:"The time from the request to the first token."`
}

func (*ModelCallTiming) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Description = "One model request of a turn. The error codes cancelled, refused and key_refused do not count " +
		"against the health of the provider. A failure on a key of the app does not count either. " +
		"Every other error code counts against the health of the provider."
	return schema
}

// TimelineEntry is the TimelineEntry schema.
type TimelineEntry struct {
	AudioOutMs           *float64           `json:"audio_out_ms,omitempty" doc:"The speech time of the agent."`
	CadenceMs            *float64           `json:"cadence_ms,omitempty" doc:"The time from the last change of the transcript to the complete turn that goes to the flow controller, the model that decides whether the agent answers the turn."`
	DecisionMs           *float64           `json:"decision_ms,omitempty" doc:"The time from the complete turn to the request to the main model, with the decision of the flow controller and the wait in the queue."`
	FirstAudibleFrameMs  *float64           `json:"first_audible_frame_ms,omitempty" doc:"The time from the last transcript revision to the first frame of the reply that is not silence on the outgoing track. At that time, the caller can first hear the reply. Different from roundtrip_ms, it does not include the wait for a long first chunk to go into the queue. It is absent if the edge does not send it." nullable:"true"`
	FirstFrameQueuedMs   *float64           `json:"first_frame_queued_ms,omitempty" doc:"The time from the last transcript revision to the first frame of the reply in the queue of the outgoing track. It is absent if the edge does not send it." nullable:"true"`
	FloorChecks          *[]FloorCheck      `json:"floor_checks,omitempty" doc:"The chorus-asr floor-control checks of this turn: the latest 40, with the oldest check first. It is absent for an agent without chorus-asr floor control."`
	Guardrail            *GuardrailCheck    `json:"guardrail,omitempty" doc:"The guardrail check of this turn. It is absent if no check ran: for an agent with no guardrail, or for a reply with no new words of the caller. A written aside is not a turn, so the router does not record its check."`
	Heard                *string            `json:"heard,omitempty" doc:"What the caller said, if the router can match it to this turn."`
	Interrupted          *bool              `json:"interrupted,omitempty" doc:"If true, the caller talked over the answer."`
	LlmTtftMs            *float64           `json:"llm_ttft_ms,omitempty" doc:"The time from the request to the model to its first token." nullable:"true"`
	ModelCalls           *[]ModelCallTiming `json:"model_calls,omitempty" doc:"The model requests of this turn, with the flow decisions and the work of the subagent."`
	ModelToFirstTextMs   *float64           `json:"model_to_first_text_ms,omitempty" doc:"The time from the main model request to the first text delta in the voice pipeline."`
	RoundtripMs          *float64           `json:"roundtrip_ms,omitempty" doc:"The time from the last transcript revision to the first published audio. It includes cadence_ms."`
	Said                 *string            `json:"said,omitempty" doc:"The answer of the agent."`
	SpeechEndToAudioMs   *float64           `json:"speech_end_to_audio_ms,omitempty" doc:"The time from the last input audio to the first output audio. The router estimates it from the STT processing time of the provider and roundtrip_ms. It does not include network transport and playback." nullable:"true"`
	SpeechEndToAudibleMs *float64           `json:"speech_end_to_audible_ms,omitempty" doc:"The time from the last input audio to the first frame of the reply that is not silence on the outgoing track. The router estimates it as it estimates speech_end_to_audio_ms. It does not include network transport and playback." nullable:"true"`
	StartedAt            time.Time          `json:"started_at"`
	SttLatencyMs         *float64           `json:"stt_latency_ms,omitempty" doc:"The decode time of the provider for the transcript that completed the turn." nullable:"true"`
	TextToTtsMs          *float64           `json:"text_to_tts_ms,omitempty" doc:"The time from the first text delta to the first TTS request."`
	TtsToAudioMs         *float64           `json:"tts_to_audio_ms,omitempty" doc:"The time from the first TTS request to the first audio chunk published to the edge."`
	TtsTtfbMs            *float64           `json:"tts_ttfb_ms,omitempty" doc:"The time from the first sentence sent to the TTS provider to the first audio." nullable:"true"`
	TurnId               string             `json:"turn_id"`
}

// TranscriptMessage is the TranscriptMessage schema.
type TranscriptMessage struct {
	Agent       *bool     `json:"agent,omitempty" doc:"If true, the agent said the message."`
	CreatedAt   time.Time `json:"created_at"`
	Generating  *bool     `json:"generating,omitempty" doc:"If true, the message is not complete: a reply that streams now, or words that a participant says now. The text is the text that the message had when the router first stored it. The remaining text arrives in the live frames of the session."`
	Id          string    `json:"id" doc:"The ID of the stored message. For words that the router heard from a participant, it is the line_id of the hearing and heard frames of the session. For other messages, it is the ID from Stream Chat."`
	Interrupted *bool     `json:"interrupted,omitempty" doc:"If true, the reply stopped before its end, because the caller talked over it or its voice failed. The text is the full planned reply. The caller heard some or none of it."`
	Name        *string   `json:"name,omitempty" doc:"The display name of the speaker, if the speaker has one."`
	Purpose     *string   `json:"purpose,omitempty" enum:"greeting,checkin,update" doc:"The reason for a message that the agent said with no request. With greeting, it is the greeting of the call. With checkin, it is a check on a caller who is quiet. With update, it is an update on work that runs now. It is absent for an answer."`
	Speaker     string    `json:"speaker" doc:"The user ID of the speaker. For the agent, it is the user ID of the agent."`
	Text        string    `json:"text"`
	TurnId      *string   `json:"turn_id,omitempty" doc:"The turn of the reply, with the same ID as in the response frames of the session."`
}
