//go:build integration

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// PermissionsSuite is about what the kind of an end user's device lets it call, with
// ROUTER_PERMISSIONS_MODE=enforce.
type PermissionsSuite struct {
	RouterSuite
	logged *lockedLog
}

func TestPermissionsSuite(t *testing.T) {
	runSuite(t, new(PermissionsSuite))
}

func (s *PermissionsSuite) SetupSuite() {
	s.sessionSearch = true
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
}

func (s *PermissionsSuite) SetupTest() {
	s.useFixture("standard")
}

// A guest has no search.run: without the operation check it would run a paid search at the
// app's cost.
func (s *PermissionsSuite) TestAGuestIsRefusedSearch() {
	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"search.run"`)
}

// The control: a check that refused every end user would refuse the signed-in one too.
func (s *PermissionsSuite) TestASignedInUserIsRefusedNothing() {
	s.NotEqual(http.StatusForbidden, s.client.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))
}

// An app that admits anonymous devices gives them the guest permissions: they are refused what a guest is refused, and
// still let into what is open to every device.
func (s *PermissionsSuite) TestAnAnonymousDeviceGetsTheGuestsAnswers() {
	status, code, message := s.refusedWith(s.anonymousClient, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Equal(`the permissions of an anonymous user do not include "search.run": sign the user in, or send the request from your server`, message)
	s.Equal(http.StatusOK, s.anonymousClient.do(http.MethodGet, "/v1/prices", nil, nil))
}

// A guest this router minted holds a token of kind authenticated: a check that read the
// token's kind alone would let it search.
func (s *PermissionsSuite) TestARouterMintedGuestIsAGuest() {
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	device := s.signedIn(auth.KindAuthenticated, minted.Id, user)

	status, code, _ := s.refusedWith(device, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
}

// Without a store, no row says which guests this node minted. A check that looked only for the row gives such a guest
// every permission of a signed-in user.
func (s *PermissionsSuite) TestAGuestMintedByANodeWithoutAStoreIsAGuest() {
	other, _, _ := s.otherNodeServingFrom(nil, nil, s.sealer, slog.New(slog.DiscardHandler))
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.on(other).do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	device := s.signedIn(auth.KindAuthenticated, minted.Id, user).on(other)

	status, code, _ := s.refusedWith(device, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
}

// The control: a node without a store must not take every id that looks like a minted guest's for a guest's, since that
// refuses a signed-in user whose id only looks like one.
func (s *PermissionsSuite) TestAUserWhoseIdOnlyLooksLikeAGuestsIsRefusedNothingByANodeWithoutAStore() {
	other, _, _ := s.otherNodeServingFrom(nil, nil, s.sealer, slog.New(slog.DiscardHandler))
	mintedID := guestPrefix + store.NewID()
	id := store.NewID()

	for _, userID := range []string{
		mintedID + "-alice",
		"alice-" + mintedID,
		guestPrefix + id + store.NewID(),
		guestPrefix + id[:31],
		guestPrefix + id + "0",
		guestPrefix + "3f2504e0-4f89-11d3-9a0c-0305e82c",
		guestPrefix + strings.ToUpper(id),
	} {
		device := s.signedIn(auth.KindAuthenticated, userID, user).on(other)

		s.Equal(http.StatusOK, device.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil), userID)
	}
}

// Stream Chat's guest endpoint needs no credential and signs a token with the app's secret that
// says no kind and never expires. The router takes no token without an expiry, so such a guest
// cannot pass for a signed-in user.
func (s *PermissionsSuite) TestAChatGuestTokenIsUnauthenticated() {
	status, code, _ := s.refusedWith(s.chatGuest(nil), http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(apierr.ErrMissingCustomer.Code, code)
}

// The control: a token for a Chat guest's id that does expire is read like any token that names a
// user and no kind.
func (s *PermissionsSuite) TestAChatGuestsIdInATokenThatExpiresIsRefusedNothing() {
	expires := time.Now().Add(time.Hour)

	s.Equal(http.StatusOK, s.chatGuest(&expires).do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))
}

// chatGuest is a device holding a token of the shape Stream Chat's guest endpoint signs: a guest
// id, when it was issued and, when expires is set, when it expires.
func (s *PermissionsSuite) chatGuest(expires *time.Time) *testClient {
	userID := "guest-" + s.utils.uuid() + "-alice"
	claims := jwt.MapClaims{"user_id": userID, "iat": time.Now().Unix()}
	if expires != nil {
		claims["exp"] = expires.Unix()
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.app.secret))
	s.Require().NoError(err)
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	return &testClient{suite: &s.RouterSuite, header: header, apiKey: s.app.key, secret: s.app.secret, kind: user, userID: userID, token: token}
}

// A server-side operation keeps its own refusal: a device is told the operation is for a
// backend, not that its kind lacks a permission.
func (s *PermissionsSuite) TestAServerSideOperationStillAnswersServerSideOnly() {
	status, code, _ := s.refusedWith(s.guestClient, http.MethodGet, "/v1/agents/configs", nil)

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.ServerSideOnly, code)
}

// A request with no credentials is unauthenticated, not refused a permission.
func (s *PermissionsSuite) TestNoCredentialsStayUnauthenticated() {
	status, code, _ := s.refusedWith(s.unauthenticatedClient, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusUnauthorized, status)
	s.Equal(apierr.ErrMissingCustomer.Code, code)
}

// The backend acting for a user is the backend: a check that read the user it names as a
// device would refuse it.
func (s *PermissionsSuite) TestTheBackendActingForAUserIsRefusedNothing() {
	acting := s.serverClient.actingFor(s.data.createGuest())

	s.NotEqual(http.StatusForbidden, acting.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))
}

// A guest tries the agent before signing up, often by voice, so a guest and an anonymous device may open the voice
// socket.
func (s *PermissionsSuite) TestAGuestOpensTheVoiceSocket() {
	for _, device := range []*testClient{s.guestClient, s.anonymousClient} {
		connection := device.opens("/v1/agents/socket")

		s.Require().NoError(connection.WriteJSON(map[string]any{"type": "start", "session": map[string]any{}}))

		s.NotEmpty(s.await(connection, "session"), string(device.kind))
	}
}

// The events socket is opened with session.read alone, and its tool_approval frame answers the
// same connector approvals as answerConversationToolApproval: checked only at the upgrade, a guest
// would answer them over the socket.
func (s *PermissionsSuite) TestAGuestIsRefusedAToolApprovalOnTheEventsSocket() {
	events := s.guestClient.opens("/v1/agents/sessions/" + s.guestClient.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	refused := s.await(events, "error")
	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Contains(refused["error"], `"tool.approve"`)
}

// An anonymous device has the guest permissions, so its tool_approval frame is refused too.
// Catches applyCommand reading the permissions from anything but the caller's own kind.
func (s *PermissionsSuite) TestAnAnonymousDevicesToolApprovalOnTheEventsSocketIsRefused() {
	events := s.anonymousClient.opens("/v1/agents/sessions/" + s.anonymousClient.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	refused := s.await(events, "error")
	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Contains(refused["error"], `"tool.approve"`)
}

// The control: a check that refused every frame would refuse the signed-in user's answer too.
func (s *PermissionsSuite) TestASignedInUsersToolApprovalOnTheEventsSocketIsAnswered() {
	events := s.client.opens("/v1/agents/sessions/" + s.client.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	s.Equal("call-1", s.await(events, "tool_approval_ignored")["tool_call_id"])
}

// The socket opens with session.read alone. Without a check of each frame, a caller that may read a
// session but not write to it would start a turn through the socket.
func (s *PermissionsSuite) TestARespondFrameNeedsThePermissionsOfCreateResponse() {
	opened := s.client.createSession(CreateSessionRequest{})

	refused := s.refusedTo(s.applyAsAReader(opened.Id, watcherCommand{Type: "respond", Text: "hello"}))

	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Equal("llm", refused["context"], "a client stops waiting for the reply")
	s.Contains(refused["error"], `"turn.create"`)
}

// Without a check, a caller that may read a session but not start a turn would cut off the agent's
// reply through the socket.
func (s *PermissionsSuite) TestAnInterruptFrameNeedsThePermissionsOfCreateResponse() {
	request := textSession(nil)
	request.Llm = pointerTo("slow/slow-model")
	opened := s.serverClient.createSession(request)
	command := s.utils.uuid()
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/respond",
		RespondRequest{RequestId: &command, Text: "First question"}, nil))

	stopsTheCommand := s.refusedTo(s.applyAsAReader(opened.Id, watcherCommand{Type: "interrupt", CommandID: command}))
	stopsTheReply := s.refusedTo(s.applyAsAReader(opened.Id, watcherCommand{Type: "interrupt"}))

	for _, refused := range []map[string]any{stopsTheCommand, stopsTheReply} {
		s.Equal(errcode.PermissionDenied, refused["code"])
		s.Contains(refused["error"], `"turn.create"`)
	}
	var receipt CommandReceipt
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/agents/sessions/"+opened.Id+"/commands/"+url.PathEscape(command), nil, &receipt))
	s.Equal("thinking", receipt.State, "the reply went on")
}

// Without a check of each frame, a caller that may read a session but not stop it would stop it
// through the socket.
func (s *PermissionsSuite) TestACloseFrameNeedsThePermissionsOfStopSession() {
	opened := s.client.createSession(CreateSessionRequest{})

	refused := s.refusedTo(s.applyAsAReader(opened.Id, watcherCommand{Type: "close"}))

	s.Equal(errcode.PermissionDenied, refused["code"])
	s.Contains(refused["error"], `"session.stop"`)
}

// A refused frame is answered only to the socket that sent it. The backend's socket must not read it as the failure of its own reply, and a reconnect must not get it again.
func (s *PermissionsSuite) TestARefusedFrameIsAnsweredOnlyToTheSocketThatSentIt() {
	s.refusedOnlyToTheSender(s.guestClient)
}

// The control: a guest has turn.create, so a check that refused every frame but tool_approval
// would refuse its reply. Its backend opens a session off the record, which answers without Chat.
func (s *PermissionsSuite) TestAGuestsRespondFrameIsAnswered() {
	opened := s.serverClient.actingFor(s.guestClient).createSession(offTheRecord())
	events := s.guestClient.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "respond", "text": "hello"}))

	s.NotEmpty(s.await(events, "responded"))
}

// The control: a guest has session.stop, so its close frame still ends the session.
func (s *PermissionsSuite) TestAGuestsCloseFrameEndsTheSession() {
	opened := s.guestClient.createSession(CreateSessionRequest{})
	events := s.guestClient.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "close"}))

	s.Eventually(func() bool {
		_, held := s.manager.Get(opened.Id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
		return !held
	}, settleFor, 10*time.Millisecond, "the guest's close did not end the session")
}

// A guest tries the agent before signing up, often by voice, so a guest and an anonymous device may open a session
// with start_voice.
func (s *PermissionsSuite) TestAGuestOpensAVoiceSession() {
	for _, device := range []*testClient{s.guestClient, s.anonymousClient} {
		status, payload := device.call(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{StartVoice: pointerTo(true)})
		s.Require().Equal(http.StatusCreated, status, "%s: %s", device.kind, payload)

		var opened Session
		s.Require().NoError(json.Unmarshal(payload, &opened))
		s.False(s.heldSession(opened.Id).Spec().Text, "%s: the session is a voice session", device.kind)
	}
}

// A device's session joins the call named after its id. When the app's backend already has a session
// on that call, the device is refused as if the id were taken, so its agent cannot join that call.
func (s *PermissionsSuite) TestADevicesVoiceSessionCannotJoinACallAnotherSessionIsOn() {
	for _, device := range []func() *testClient{s.data.createGuest, s.data.createAnonymous, s.data.createUser} {
		call := s.callOfABackendSession(streamapp.AgentCallType)
		device := device()

		status, code, message := s.refusedWith(device, http.MethodPost, "/v1/agents/sessions",
			CreateSessionRequest{Id: &call, StartVoice: pointerTo(true)})

		s.Equal(http.StatusConflict, status, device.kind)
		s.Equal(errcode.Conflict, code, device.kind)
		s.Equal(fmt.Sprintf(`the session with ID %q already exists`, call), message, device.kind)
	}
}

// The app's own phone call on the call is as much on it as a session: no device's session joins it
// either, and the app's own customer is no exception.
func (s *PermissionsSuite) TestADevicesSessionCannotJoinACallOfTheAppsOwnPhoneLeg() {
	for _, device := range []func() *testClient{s.data.createGuest, s.data.createAnonymous, s.data.createUser} {
		call := s.callOfAnOwnPhoneLeg()
		device := device()

		status, code, message := s.refusedWith(device, http.MethodPost, "/v1/agents/sessions",
			CreateSessionRequest{Id: &call, StartVoice: pointerTo(true)})

		s.Equal(http.StatusConflict, status, device.kind)
		s.Equal(errcode.Conflict, code, device.kind)
		s.Equal(fmt.Sprintf(`the session with ID %q already exists`, call), message, device.kind)
	}
}

// A text session of a device is refused the same way: a signed-in user may turn it into a voice session
// later, and that takes no hold on the call, so the id is refused here.
func (s *PermissionsSuite) TestADevicesTextSessionCannotJoinACallAnotherSessionIsOn() {
	for _, device := range []func() *testClient{s.data.createGuest, s.data.createUser} {
		call := s.callOfABackendSession(streamapp.AgentCallType)
		device := device()

		status, code, _ := s.refusedWith(device, http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{Id: &call})

		s.Equal(http.StatusConflict, status, device.kind)
		s.Equal(errcode.Conflict, code, device.kind)
	}
}

// The control: with nothing on the call, a device's text session opens on it.
func (s *PermissionsSuite) TestADevicesTextSessionOpensOnACallNoSessionIsOn() {
	call := s.callNoSessionIsOn()

	opened := s.data.createGuest().createSession(CreateSessionRequest{Id: &call})

	s.Equal(call, opened.Id)
	s.True(s.heldSession(opened.Id).Spec().Text)
}

// The control: with no session on the call, the same request opens the device's session.
func (s *PermissionsSuite) TestADevicesVoiceSessionOpensOnACallNoSessionIsOn() {
	call := s.callNoSessionIsOn()

	opened := s.data.createGuest().createSession(CreateSessionRequest{Id: &call, StartVoice: pointerTo(true)})

	s.Equal(call, s.heldSession(opened.Id).Spec().CallID)
}

// A call of another type is another call, even with the same id: the device's session opens.
func (s *PermissionsSuite) TestADevicesVoiceSessionOpensBesideABackendSessionOnACallOfAnotherType() {
	call := s.callOfABackendSession("default")

	opened := s.data.createGuest().createSession(CreateSessionRequest{Id: &call, StartVoice: pointerTo(true)})

	s.Equal(call, s.heldSession(opened.Id).Spec().CallID)
}

// The backend may still put a second session on a call it has a session on.
func (s *PermissionsSuite) TestTheBackendsVoiceSessionOpensOnACallItsOtherSessionIsOn() {
	call := s.callOfABackendSession(streamapp.AgentCallType)

	opened := s.serverClient.createSession(CreateSessionRequest{Id: &call, StartVoice: pointerTo(true)})

	s.Equal(call, s.heldSession(opened.Id).Spec().CallID)
}

// callOfABackendSession is the id of a call of callType that a voice session of the backend is on.
func (s *PermissionsSuite) callOfABackendSession(callType string) string {
	call := s.callNoSessionIsOn()
	s.serverClient.createSession(CreateSessionRequest{
		Call: &SessionCall{Type: callType, Id: call}, StartVoice: pointerTo(true),
	})
	return call
}

// callOfAnOwnPhoneLeg is the id of an agent call that the test app's own phone leg is on, with no session.
func (s *PermissionsSuite) callOfAnOwnPhoneLeg() string {
	call := s.callNoSessionIsOn()
	at := time.Now()
	s.Require().NoError(s.store.CallLegs.PlaceOn(context.Background(), &store.CallLeg{
		Token: s.utils.uuid(), CustomerID: s.customerID(), OrganizationID: s.utils.uuid(), StreamAppPK: s.appID(),
		CallType: streamapp.AgentCallType, CallID: call, Vendor: "telnyx", Direction: store.Outbound,
		LocalNumber: s.utils.number(), RemoteNumber: s.utils.number(), PlacedAt: &at,
	}, store.NamedCall{Scope: store.AppOf(s.appID(), 0)}, nil))
	return call
}

// callNoSessionIsOn is the id of a new agent call, in a Stream app of the test app's own: only such
// an app may name a call.
func (s *PermissionsSuite) callNoSessionIsOn() string {
	app := streamAppID()
	s.useApp(s.numberedApp(app))
	s.giveApp(s.customerID(), app, "key-"+s.customerID())
	return "call-" + s.utils.uuid()
}

// A video source that the agent config sets is the app's choice, and a guest cannot change it. Refusing it would leave
// the guest with no session of that config, so the session opens without video. A signed-in user keeps it.
func (s *PermissionsSuite) TestAGuestsSessionOpensWithoutTheConfigsVideo() {
	configID := s.videoConfig()

	guests := s.heldSession(s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID}).Id)
	users := s.heldSession(s.data.createUser().createSession(CreateSessionRequest{ConfigId: &configID}).Id)

	s.Empty(guests.Spec().VideoSource)
	s.Equal("camera", users.Spec().VideoSource)
}

// The vision skill turns the camera on as a video source does. A guest's session keeps the skill for
// images and captures nothing, and a signed-in user's session still captures.
func (s *PermissionsSuite) TestAGuestsSessionOfAVisionConfigCapturesNoVideo() {
	configID := s.visionConfig()

	guests := s.heldSession(s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID}).Id)
	users := s.heldSession(s.data.createUser().createSession(CreateSessionRequest{ConfigId: &configID}).Id)

	s.False(guests.CapturesVideo())
	s.True(users.CapturesVideo())
}

// A recorded clip shows the agent what a camera saw, so it needs session.video too.
func (s *PermissionsSuite) TestAGuestIsRefusedRecordedClips() {
	opened := s.guestClient.createSession(CreateSessionRequest{})

	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", clipResponse)

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Equal(`the permissions of a guest do not include "session.video": sign the user in, or send the request from your server`, message)
}

// The control: a check that refused every device's clip would refuse the signed-in user's too.
func (s *PermissionsSuite) TestASignedInUsersRecordedClipIsNotRefused() {
	user := s.data.createUser()
	opened := user.createSession(CreateSessionRequest{})

	status, code, _ := s.refusedWith(user, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", clipResponse)

	s.NotEqual(errcode.PermissionDenied, code, status)
}

// A larger output budget or a longer think raises what one turn costs the app, so each needs turn.settings.
func (s *PermissionsSuite) TestAGuestIsRefusedTheSettingsOfATurn() {
	opened := s.guestClient.createSession(CreateSessionRequest{})

	for field, asked := range settingsResponses {
		status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", asked)

		s.Equal(http.StatusForbidden, status, field)
		s.Equal(errcode.PermissionDenied, code, field)
		s.Equal(`the permissions of a guest do not include "turn.settings": sign the user in, or send the request from your server`, message, field)
	}
}

// A file is read at the router's cost and kept in every later turn's context, so it needs turn.files.
func (s *PermissionsSuite) TestAGuestIsRefusedAFile() {
	opened := s.guestClient.createSession(CreateSessionRequest{})

	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", fileResponse)

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Equal(`the permissions of a guest do not include "turn.files": sign the user in, or send the request from your server`, message)
}

// The control: a check that refused every device's settings or file would refuse the signed-in user's too.
func (s *PermissionsSuite) TestASignedInUsersSettingsAndFileAreNotRefused() {
	user := s.data.createUser()
	opened := user.createSession(CreateSessionRequest{})

	for field, asked := range map[string]CreateResponseRequest{
		"reasoning_effort": settingsResponses["reasoning_effort"], "max_output_tokens": settingsResponses["max_output_tokens"],
		"files": fileResponse,
	} {
		status, code, _ := s.refusedWith(user, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", asked)

		s.NotEqual(errcode.PermissionDenied, code, "%s: %d", field, status)
	}
}

// A guest may talk to the agent, so its voice note is heard and answered.
func (s *PermissionsSuite) TestAGuestsVoiceNoteIsHeardAndAnswered() {
	s.useApp(s.data.createApp())
	opened := s.guestClient.createSession(CreateSessionRequest{})
	since := time.Now().UTC()

	status, body := s.guestClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", s.voiceNote("guest"))

	s.Equal(http.StatusAccepted, status, string(body))
	s.meteredRows(routing.STT, since, 1)
}

func (s *PermissionsSuite) TestAnAnonymousUsersVoiceNoteIsHeardAndAnswered() {
	s.useApp(s.data.createApp())
	opened := s.anonymousClient.createSession(CreateSessionRequest{})
	since := time.Now().UTC()

	status, body := s.anonymousClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", s.voiceNote("anonymous"))

	s.Equal(http.StatusAccepted, status, string(body))
	s.meteredRows(routing.STT, since, 1)
}

// The control: a check that refused every device's voice note would refuse the signed-in user's too.
func (s *PermissionsSuite) TestASignedInUsersVoiceNoteIsHeardAndAnswered() {
	s.useApp(s.data.createApp())
	opened := s.client.createSession(CreateSessionRequest{})
	since := time.Now().UTC()

	status := s.client.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", s.voiceNote("user"), nil)

	s.Equal(http.StatusAccepted, status)
	s.meteredRows(routing.STT, since, 1)
}

// The backend is never refused, whoever it acts for.
func (s *PermissionsSuite) TestTheBackendsVoiceNoteIsHeardAndAnswered() {
	s.useApp(s.data.createApp())
	opened := s.serverClient.actingFor(s.client).createSession(CreateSessionRequest{})
	since := time.Now().UTC()

	status, body := s.serverClient.actingFor(s.client).call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", s.voiceNote("backend"))

	s.Equal(http.StatusAccepted, status, string(body))
	s.meteredRows(routing.STT, since, 1)
}

// A video source in the guest's own request is refused, even on a config with a video of its own. The guest asked for
// that video, and a session without it would not tell the guest why.
func (s *PermissionsSuite) TestAGuestAskingForVideoIsRefused() {
	configID := s.videoConfig()

	for _, request := range []CreateSessionRequest{
		{Video: &SessionVideo{Source: pointerTo("screen")}},
		{ConfigId: &configID, Video: &SessionVideo{Source: pointerTo("screen")}},
	} {
		status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions", request)

		s.Equal(http.StatusForbidden, status)
		s.Equal(errcode.PermissionDenied, code)
		s.Contains(message, `"session.video"`)
	}
}

// A guest has no session.memory: without the check its session would recall and store memories
// under its user.
func (s *PermissionsSuite) TestAGuestIsRefusedMemory() {
	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions",
		CreateSessionRequest{Memory: &SessionMemory{Enabled: true}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.memory"`)
}

// A fork is a session the device opens, as createSession is, so it is checked. Without the check, a guest could get an
// incognito session by forking its own. The parent is stopped, so the router builds the fork from the parent's stored
// row. A live parent's spec was already checked when the parent opened.
func (s *PermissionsSuite) TestAGuestsForkIsChecked() {
	opened := s.guestClient.createSession(CreateSessionRequest{})
	s.guestClient.stopSession(opened.Id)

	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork",
		ForkSessionRequest{Incognito: pointerTo(true)})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.incognito"`)
}

// A video source that the backend sent is the backend's choice, and a guest's fork copies it. Refusing it would stop the
// guest from ever forking the session, so the fork opens without it. The parent keeps it.
func (s *PermissionsSuite) TestAGuestsForkOfABackendOpenedSessionOpensWithoutItsVideo() {
	guest := s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{Video: &SessionVideo{Source: pointerTo("screen")}})

	forked := guest.forkSession(opened.Id, ForkSessionRequest{})

	s.Empty(s.heldSession(forked.Id).Spec().VideoSource)
	s.Equal("screen", s.heldSession(opened.Id).Spec().VideoSource)
}

// The backend turned memory on for its session, so a guest's fork opens without it, as with video.
// A signed-in user keeps it: a drop for every caller would take it from everyone.
func (s *PermissionsSuite) TestAGuestsForkOfABackendOpenedSessionOpensWithoutItsMemory() {
	guest, user := s.data.createGuest(), s.data.createUser()
	opened := func(client *testClient) string {
		return s.serverClient.actingFor(client).createSession(CreateSessionRequest{
			Memory: &SessionMemory{Enabled: true, UserId: &client.userID},
		}).Id
	}

	guests := s.heldSession(guest.forkSession(opened(guest), ForkSessionRequest{}).Id)
	users := s.heldSession(user.forkSession(opened(user), ForkSessionRequest{}).Id)

	s.Empty(guests.Spec().Memory.UserID)
	s.Equal(user.userID, users.Spec().Memory.UserID)
}

// What the fork request asks for is the guest's own asking, so it is still refused on a backend's
// session. The refusal names only that: the memory the backend chose is dropped, not refused.
func (s *PermissionsSuite) TestAGuestsForkOfABackendOpenedSessionIsRefusedWhatItAsksFor() {
	guest := s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: &guest.userID},
	})

	status, code, message := s.refusedWith(guest, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork",
		ForkSessionRequest{Incognito: pointerTo(true)})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Equal(`the permissions of a guest do not include "session.incognito": sign the user in, or send the request from your server`, message)
}

// The control: a guest's fork of its own session asks for nothing new, so it is let in.
func (s *PermissionsSuite) TestAGuestsForkOfItsOwnSessionIsLetIn() {
	opened := s.guestClient.createSession(CreateSessionRequest{})

	s.guestClient.forkSession(opened.Id, ForkSessionRequest{})
}

// A guest session that keeps memory can exist only in shadow. A fork of it is refused the memory, not stripped of it,
// because the session is the guest's. Enforce never opens such a session for a guest, so the test makes one: the guest
// carries on a backend's session, and the router does not check permissions that session already used.
func (s *PermissionsSuite) TestAGuestsForkOfItsOwnSessionIsRefusedWhatItKept() {
	guest := s.data.createGuest()
	ctx := reqctx.WithIdentity(context.Background(), reqctx.Identity{
		AppID: s.customerID(), Caller: routing.Caller{UserID: guest.userID, Verified: true}, Kind: auth.KindGuest,
	})
	spec := session.Spec{Origin: session.OriginBackend, CustomerID: s.customerID(), Text: true, BackendOpened: true,
		Attribution: routing.Attribution{APIKey: "key"}, Memory: session.MemorySpec{UserID: guest.userID}}
	spec.CarriedOn(CallerFrom(ctx), auth.KindGuest)
	opened, err := s.router.sessions.Create(ctx, spec)
	s.Require().NoError(err)

	status, code, message := s.refusedWith(guest, http.MethodPost, "/v1/agents/sessions/"+opened.ID()+"/fork",
		ForkSessionRequest{Messages: pointerTo(false)})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.memory"`)
}

// A resume carries an ended conversation on, with the tools the device sends. Without the check, a guest could give the
// model tools it may not declare.
func (s *PermissionsSuite) TestAGuestsResumeIsChecked() {
	opened := s.guestClient.createSession(CreateSessionRequest{})
	s.guestClient.stopSession(opened.Id)
	executor := SessionToolExecutorClient

	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{{Name: "lookup", Description: "looks it up", Executor: &executor}}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.tools"`)
}

// The app's backend chose the features of a session it opened for a guest, so a carry-on that adds nothing keeps the
// search and scheduling its config turns on. Checking the carry-on in full would take them away.
func (s *PermissionsSuite) TestAGuestCarryingOnABackendOpenedSessionKeepsItsFeatures() {
	configID, guest := s.schedulingConfig(), s.data.createGuest()
	acting := s.serverClient.actingFor(guest)
	opened := acting.createSession(CreateSessionRequest{ConfigId: &configID})
	acting.stopSession(opened.Id)

	status, payload := guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

	s.Require().Equal(http.StatusOK, status, string(payload))
	carried := s.heldSession(opened.Id)
	s.Contains(carried.Tools(), "search")
	s.True(carried.Spec().Scheduling.Enabled)
}

// The agent config is the app's choice, and a guest cannot change it, so a guest that resumes a backend's session from its
// row keeps what the config turned on after the backend opened it. A new guest session on that config goes without it.
func (s *PermissionsSuite) TestAGuestResumingABackendOpenedSessionKeepsWhatTheConfigTurnedOnLater() {
	var plain AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		AgentConfigRequest{Name: "agent-" + s.utils.uuid()}, &plain))
	configID, guest := plain.Id, s.data.createGuest()
	acting := s.serverClient.actingFor(guest)
	opened := acting.createSession(CreateSessionRequest{ConfigId: &configID})
	acting.stopSession(opened.Id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+configID,
		AgentConfigPatch{Scheduling: &AgentScheduling{Enabled: pointerTo(true)}}, nil))

	status, payload := guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

	s.Require().Equal(http.StatusOK, status, string(payload))
	s.True(s.heldSession(opened.Id).Spec().Scheduling.Enabled)
	s.False(s.heldSession(guest.createSession(CreateSessionRequest{ConfigId: &configID}).Id).Spec().Scheduling.Enabled)
}

// What a carry-on of a backend's session adds is what the guest asks for. Without the check, a guest could give the
// model tools by resuming a session its backend opened.
func (s *PermissionsSuite) TestAGuestCarryingOnABackendOpenedSessionIsCheckedForWhatItAdds() {
	configID, guest := s.schedulingConfig(), s.data.createGuest()
	acting := s.serverClient.actingFor(guest)
	opened := acting.createSession(CreateSessionRequest{ConfigId: &configID})
	acting.stopSession(opened.Id)
	executor := SessionToolExecutorClient

	status, code, message := s.refusedWith(guest, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{{Name: "lookup", Description: "looks it up", Executor: &executor}}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.tools"`)
}

// A backend's session with its own tools has used session.tools, but a guest resuming it with
// other tools writes what the model reads: skipped by name, they would never be checked.
func (s *PermissionsSuite) TestAGuestReplacingTheToolsOfABackendOpenedSessionIsChecked() {
	opened := s.backendSessionWithATool(s.data.createGuest())
	executor := SessionToolExecutorClient

	status, code, message := s.refusedWith(opened.guest, http.MethodPost, "/v1/agents/sessions/"+opened.id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{{Name: "lookup", Description: "looks it up", Executor: &executor}}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.tools"`)
}

// The backend's tools sent back by the guest are the guest's to answer, no longer the backend's:
// a check by content alone would let the guest answer them.
func (s *PermissionsSuite) TestAGuestDeclaringTheToolsOfABackendOpenedSessionIsChecked() {
	opened := s.backendSessionWithATool(s.data.createGuest())

	status, code, message := s.refusedWith(opened.guest, http.MethodPost, "/v1/agents/sessions/"+opened.id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{backendTool}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.tools"`)
}

// The control: a guest resuming the backend's session without tools adds none, so it is let in.
func (s *PermissionsSuite) TestAGuestResumingABackendOpenedSessionWithoutToolsIsLetIn() {
	opened := s.backendSessionWithATool(s.data.createGuest())

	status, payload := opened.guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.id+"/resume", ResumeSessionRequest{})

	s.Require().Equal(http.StatusOK, status, string(payload))
}

// Starting voice on a backend's session carried on is refused too. The operation check refuses it
// before the session is reopened: startSessionVoice needs session.update, which a guest does not have.
func (s *PermissionsSuite) TestAGuestStartingVoiceOnABackendOpenedSessionIsRefused() {
	configID, guest := s.schedulingConfig(), s.data.createGuest()
	acting := s.serverClient.actingFor(guest)
	opened := acting.createSession(CreateSessionRequest{ConfigId: &configID})
	acting.stopSession(opened.Id)

	status, code, message := s.refusedWith(guest, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/voice", nil)

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Equal(`the permissions of a guest do not include "session.update": sign the user in, or send the request from your server`, message)
}

// Who opened a session decides how a carry-on of it is checked, not who carried it on last: a
// guest's second carry-on of its backend's session, ended in this process each time, is still
// checked only for what it adds, and keeps the memory, search and scheduling the backend chose.
func (s *PermissionsSuite) TestAGuestsSecondCarryOnOfABackendOpenedSessionKeepsItsFeatures() {
	configID, guest := s.schedulingConfig(), s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{
		ConfigId: &configID, Memory: &SessionMemory{Enabled: true, UserId: &guest.userID},
	})

	for carryOn := range 2 {
		s.endHere(opened.Id)
		status, payload := guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})
		s.Require().Equal(http.StatusOK, status, "carry-on %d: %s", carryOn+1, payload)
	}

	carried := s.heldSession(opened.Id)
	s.Equal(guest.userID, carried.Spec().Memory.UserID)
	s.Contains(carried.Tools(), "search")
	s.True(carried.Spec().Scheduling.Enabled)
}

// The session does not keep the permissions a carry-on inherited. If it kept them, a guest's fork
// of a backend's session that the guest carried on would keep the memory the backend chose.
func (s *PermissionsSuite) TestAGuestsForkOfACarriedOnBackendSessionDropsItsMemory() {
	guest := s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: &guest.userID},
	})
	s.endHere(opened.Id)
	status, payload := guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})
	s.Require().Equal(http.StatusOK, status, string(payload))

	forked := guest.forkSession(opened.Id, ForkSessionRequest{})

	s.Empty(s.heldSession(forked.Id).Spec().Memory.UserID)
}

// The backend's own carry-on leaves no inherited tools behind. If it did, a guest that resumes
// after it with the backend's tools would answer them unchecked.
func (s *PermissionsSuite) TestAGuestDeclaringTheBackendsToolsAfterABackendCarryOnIsChecked() {
	opened := s.backendSessionWithATool(s.data.createGuest())
	status, payload := s.serverClient.actingFor(opened.guest).call(http.MethodPost,
		"/v1/agents/sessions/"+opened.id+"/resume", ResumeSessionRequest{})
	s.Require().Equal(http.StatusOK, status, string(payload))
	s.endHere(opened.id)

	status, code, message := s.refusedWith(opened.guest, http.MethodPost, "/v1/agents/sessions/"+opened.id+"/resume",
		ResumeSessionRequest{Tools: &[]SessionTool{backendTool}})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"session.tools"`)
}

// The control: a guest carrying on a session it opened itself is still checked.
func (s *PermissionsSuite) TestAGuestCarryingOnItsOwnSessionIsChecked() {
	configID := s.schedulingConfig()
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.guestClient.stopSession(opened.Id)

	s.Require().Equal(http.StatusOK, s.guestClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume",
		ResumeSessionRequest{}, nil))

	carried := s.heldSession(opened.Id)
	s.NotContains(carried.Tools(), "search")
	s.False(carried.Spec().Scheduling.Enabled)
}

// Search and the scheduling tools are on in the agent config, not asked for by the device, so a
// guest's session opens without them rather than being refused. A signed-in user keeps both: a
// drop for every caller would take them from everyone.
func (s *PermissionsSuite) TestAGuestSessionHasNoSearchOrScheduling() {
	configID := s.schedulingConfig()

	guests := s.heldSession(s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID}).Id)
	users := s.heldSession(s.data.createUser().createSession(CreateSessionRequest{ConfigId: &configID}).Id)

	s.NotContains(guests.Tools(), "search")
	s.NotContains(guests.Tools(), "schedule_task")
	s.False(guests.Spec().Scheduling.Enabled, "the scheduling tools would be offered to the guest")
	s.Contains(users.Tools(), "search")
	s.Contains(users.Tools(), "schedule_task")
}

// The backend opening a voice session for a user is the backend: a check that read the user it
// names as a device would refuse it.
func (s *PermissionsSuite) TestTheBackendSessionIsNotChecked() {
	guest := s.data.createGuest()

	s.serverClient.actingFor(guest).createSession(CreateSessionRequest{
		StartVoice: pointerTo(true), Memory: &SessionMemory{Enabled: true, UserId: &guest.userID},
	})
}

// ShadowPermissionsSuite is the permissions suite's router with ROUTER_PERMISSIONS_MODE=shadow. It
// runs before the parallel suites, since ShadowSocketSessionSuite moves the counters its tests read.
type ShadowPermissionsSuite struct {
	RouterSuite
	logged *lockedLog
}

func TestShadowPermissionsSuite(t *testing.T) {
	runSerialSuite(t, new(ShadowPermissionsSuite))
}

func (s *ShadowPermissionsSuite) SetupSuite() {
	s.permissionsMode = config.PermissionsShadow
	s.sessionSearch = true
	s.logged = &lockedLog{}
	s.logs = s.logged
	s.RouterSuite.SetupSuite()
}

func (s *ShadowPermissionsSuite) SetupTest() {
	s.useFixture("standard")
}

// Shadow answers the request as usual, and counts the refusal that enforce makes.
func (s *ShadowPermissionsSuite) TestAGuestIsRefusedInShadowOnlyInTheLog() {
	counted := permission.WouldRefuse.WithLabelValues("operation", string(auth.KindGuest), "search")
	before := testutil.ToFloat64(counted)

	s.NotEqual(http.StatusForbidden, s.guestClient.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))

	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// In shadow the guest's tool_approval frame is applied, and counted as the refusal that enforce makes.
func (s *ShadowPermissionsSuite) TestAGuestsToolApprovalOnTheEventsSocketIsOnlyCounted() {
	counted := permission.WouldRefuse.WithLabelValues("operation", string(auth.KindGuest), "answerConversationToolApproval")
	before := testutil.ToFloat64(counted)
	events := s.guestClient.opens("/v1/agents/sessions/" + s.guestClient.createSession(CreateSessionRequest{}).Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	s.Equal("call-1", s.await(events, "tool_approval_ignored")["tool_call_id"])
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// A router-minted guest keeps its guest kind when its socket lands on another node. The node running the
// session counts that socket's tool_approval once, as a guest's.
func (s *ShadowPermissionsSuite) TestAMintedGuestsToolApprovalFromAnotherNodeIsCountedAsAGuestsOnce() {
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	guest := s.signedIn(auth.KindAuthenticated, minted.Id, user)
	opened := guest.createSession(CreateSessionRequest{})
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, string(auth.KindGuest), permission.AnswerConversationToolApproval)
	before := testutil.ToFloat64(counted)
	events := guest.on(s.otherNode()).opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))

	s.Equal("call-1", s.await(events, "tool_approval_ignored")["tool_call_id"])
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// In shadow a frame that enforce would refuse is applied, and counted once.
func (s *ShadowPermissionsSuite) TestARespondFrameIsOnlyCounted() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, "", permission.CreateResponse)
	before := testutil.ToFloat64(counted)
	opened := s.serverClient.createSession(offTheRecord())
	events := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")

	s.applyAsAReader(opened.Id, watcherCommand{Type: "respond", Text: "hello"})

	s.NotEmpty(s.await(events, "responded"))
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// A frame that needs no more than the socket was counted when the socket opened. Counted again, it
// would show a refusal for every frame of the socket.
func (s *ShadowPermissionsSuite) TestAFrameThatNeedsOnlyTheSocketIsNotCountedAgain() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, "", permission.WatchSession)
	before := testutil.ToFloat64(counted)
	opened := s.serverClient.createSession(offTheRecord())

	s.applyAsAReader(opened.Id, watcherCommand{Type: "tool_hold"})

	s.Equal(0.0, testutil.ToFloat64(counted)-before)
}

// enforcingTheApp is enforcingApps in shadow for the suite's app.
func (s *ShadowPermissionsSuite) enforcingTheApp() {
	s.enforcingApps(config.PermissionsShadow, s.customerID())
}

// enforcingApps puts the given apps on the enforce list while the router runs in mode.
func (s *ShadowPermissionsSuite) enforcingApps(mode config.PermissionsMode, apps ...string) {
	shadow := s.router.permissions
	s.router.permissions = permission.NewChecker(config.Permissions{Mode: mode,
		EnforceApps: apps}, slog.New(slog.DiscardHandler))
	s.T().Cleanup(func() { s.router.permissions = shadow })
}

// A frame is checked in the mode of its own app: a check given another app id would only count the
// frame in an app that is listed for enforce.
func (s *ShadowPermissionsSuite) TestAFrameIsRefusedInAnAppListedForEnforce() {
	s.enforcingTheApp()
	opened := s.serverClient.createSession(offTheRecord())

	refused := s.refusedTo(s.applyAsAReader(opened.Id, watcherCommand{Type: "respond", Text: "hello"}))

	s.Equal(errcode.PermissionDenied, refused["code"])
}

// The router checks an operation in the mode of the caller's app. With a wrong app id, a guest in a
// listed app is only counted.
func (s *ShadowPermissionsSuite) TestAGuestIsRefusedAnOperationInAnAppListedForEnforce() {
	s.enforcingTheApp()

	status, code, message := s.refusedWith(s.guestClient, http.MethodPost, "/v1/search", SearchRequest{Query: "anything"})

	s.Equal(http.StatusForbidden, status)
	s.Equal(errcode.PermissionDenied, code)
	s.Contains(message, `"search.run"`)
}

// Control: an app that is not on the enforce list stays in shadow. Its guest is counted and let through.
func (s *ShadowPermissionsSuite) TestAGuestIsOnlyCountedInAnAppNotListedForEnforce() {
	s.enforcingApps(config.PermissionsShadow, s.utils.uuid())
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, string(auth.KindGuest), "search")
	before := testutil.ToFloat64(counted)

	s.Equal(http.StatusOK, s.guestClient.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))

	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// A close frame that is refused does not end the socket as the caller's own close. If the socket were marked closed
// before the check, the access line would say client_closed for a session that is still running.
func (s *ShadowPermissionsSuite) TestARefusedCloseFrameIsNotTheCallersClose() {
	s.enforcingTheApp()
	userID := s.utils.uuid()
	owner := session.Owner{CustomerID: s.customerID(), UserID: userID, Kind: readerKind}
	opened, err := s.router.sessions.Create(s.T().Context(), session.Spec{Origin: session.OriginOf(routing.Caller{UserID: userID}.ServerSide, readerKind), CustomerID: s.customerID(), Text: true,
		Incognito: true, Attribution: routing.Attribution{APIKey: "key"},
		Caller: routing.Caller{UserID: userID}, CallerKind: readerKind})
	s.Require().NoError(err)
	var closing atomic.Bool

	seat := session.Seat{Owner: owner}
	watching, detach := opened.WatchAs(seat)
	defer detach()

	s.router.applyCommand(s.T().Context(), opened, seat, watching, routing.Caller{UserID: userID}, routing.Client{},
		watcherCommand{Type: "close"}, &closing)

	s.False(closing.Load())
	_, held := s.router.sessions.Get(opened.ID(), owner)
	s.True(held, "the session is still running")
}

// A guest the router minted holds a token of kind authenticated, so the metric must count it as a guest. Under its
// token's kind it would hide among signed-in users.
func (s *ShadowPermissionsSuite) TestARouterMintedGuestIsCountedAsAGuest() {
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	device := s.signedIn(auth.KindAuthenticated, minted.Id, user)
	counted := permission.WouldRefuse.WithLabelValues("operation", string(auth.KindGuest), "search")
	before := testutil.ToFloat64(counted)

	s.NotEqual(http.StatusForbidden, device.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))

	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// Shadow takes nothing out of a guest's session and refuses it nothing, and still counts each
// feature enforce would have taken out or refused.
func (s *ShadowPermissionsSuite) TestShadowDropsNothing() {
	configID := s.schedulingConfig()
	counted := func(check string, name permission.Name) prometheus.Counter {
		return permission.WouldRefuse.WithLabelValues(check, string(auth.KindGuest), string(name))
	}
	searches := testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.SearchRun))
	schedules := testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.TaskManage))
	memories := testutil.ToFloat64(counted(permission.CheckSessionRefuse, permission.SessionMemory))

	guests := s.heldSession(s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID}).Id)
	s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID, Memory: &SessionMemory{Enabled: true}})

	s.Contains(guests.Tools(), "search")
	s.True(guests.Spec().Scheduling.Enabled)
	s.Equal(2.0, testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.SearchRun))-searches)
	s.Equal(2.0, testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.TaskManage))-schedules)
	s.Equal(1.0, testutil.ToFloat64(counted(permission.CheckSessionRefuse, permission.SessionMemory))-memories)
}

// In shadow mode no feature is ever taken out of a session. When a guest or its backend continues a
// session that ended in this process, the session keeps all of them.
func (s *ShadowPermissionsSuite) TestShadowCarryOnsOfASessionEndedHereKeepTheConfigsFeatures() {
	configID := s.schedulingConfig()
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})

	for _, carrier := range []*testClient{s.guestClient, s.serverClient.actingFor(s.guestClient)} {
		s.endHere(opened.Id)
		s.Require().Equal(http.StatusOK, carrier.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
		s.Contains(s.heldSession(opened.Id).Tools(), "search")
		s.True(s.heldSession(opened.Id).Spec().Scheduling.Enabled)
	}
}

// Shadow keeps the config's video in a guest's session, and counts it as the feature enforce would
// take out.
func (s *ShadowPermissionsSuite) TestShadowKeepsTheConfigsVideoAndCountsIt() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SessionVideo))
	before := testutil.ToFloat64(counted)
	configID := s.videoConfig()

	guests := s.heldSession(s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID}).Id)

	s.Equal("camera", guests.Spec().VideoSource)
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// In shadow a guest's recorded clip goes on, and is counted as the refusal that enforce makes.
func (s *ShadowPermissionsSuite) TestAGuestsRecordedClipIsOnlyCounted() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, string(auth.KindGuest), permission.ResponseVideos)
	before := testutil.ToFloat64(counted)
	opened := s.guestClient.createSession(CreateSessionRequest{})

	_, code, _ := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", clipResponse)

	s.NotEqual(errcode.PermissionDenied, code)
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// In shadow a guest's settings and file go on, and each is counted as the refusal that enforce makes.
func (s *ShadowPermissionsSuite) TestAGuestsSettingsAndFileAreOnlyCounted() {
	opened := s.guestClient.createSession(CreateSessionRequest{})
	for variant, asked := range map[string]CreateResponseRequest{
		permission.ResponseSettings: settingsResponses["reasoning_effort"], permission.ResponseFiles: fileResponse,
	} {
		counted := permission.WouldRefuse.WithLabelValues(permission.CheckOperation, string(auth.KindGuest), variant)
		before := testutil.ToFloat64(counted)

		_, code, _ := s.refusedWith(s.guestClient, http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/responses", asked)

		s.NotEqual(errcode.PermissionDenied, code, variant)
		s.Equal(1.0, testutil.ToFloat64(counted)-before, variant)
	}
}

// Shadow keeps the memory the backend chose in a guest's fork, and counts it as the feature enforce
// would take out.
func (s *ShadowPermissionsSuite) TestShadowKeepsTheMemoryOfABackendOpenedSessionInAGuestsFork() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SessionMemory))
	guest := s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{
		Memory: &SessionMemory{Enabled: true, UserId: &guest.userID},
	})
	before := testutil.ToFloat64(counted)

	forked := s.heldSession(guest.forkSession(opened.Id, ForkSessionRequest{}).Id)

	s.Equal(guest.userID, forked.Spec().Memory.UserID)
	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// A feature the agent config never turned on is not one enforce would take out: counted anyway,
// shadow would show every guest session losing scheduling.
func (s *ShadowPermissionsSuite) TestShadowCountsOnlyFeaturesTheSessionHas() {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		AgentConfigRequest{Name: "agent-" + s.utils.uuid()}, &created))
	counted := func(check string, name permission.Name) prometheus.Counter {
		return permission.WouldRefuse.WithLabelValues(check, string(auth.KindGuest), string(name))
	}
	searches := testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.SearchRun))
	schedules := testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.TaskManage))

	s.guestClient.createSession(CreateSessionRequest{ConfigId: &created.Id})

	s.Equal(1.0, testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.SearchRun))-searches)
	s.Equal(0.0, testutil.ToFloat64(counted(permission.CheckSessionDrop, permission.TaskManage))-schedules)
}

// An agent that names no search has no search tool, on a router that routes search too. If shadow
// counted it, the agent's guest sessions would show a search they never had.
func (s *ShadowPermissionsSuite) TestAnAgentThatNamesNoSearchCountsNoSearch() {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs",
		AgentConfigRequest{Name: "agent-" + s.utils.uuid(), Search: pointerTo("none")}, &created))
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SearchRun))
	before := testutil.ToFloat64(counted)

	s.guestClient.createSession(CreateSessionRequest{ConfigId: &created.Id})

	s.Equal(0.0, testutil.ToFloat64(counted)-before)
}

// The line that shadow logs for a session names the app once, though the line and the request both carry it.
func (s *ShadowPermissionsSuite) TestTheSessionLineNamesTheAppOnce() {
	s.useApp(s.data.createApp())
	s.guestClient.createSession(CreateSessionRequest{ConfigId: pointerTo(s.schedulingConfig())})

	var line string
	for logged := range strings.Lines(s.logged.String()) {
		if strings.Contains(logged, "would take a feature out of a device's session") {
			line = logged
		}
	}
	s.Require().NotEmpty(line, "shadow logged no line for the guest's session")
	s.Equal(1, strings.Count(line, " app_id="), line)
	s.Contains(line, " app_id="+s.customerID()+" ")
}

// Off is the switch for an incident, so it refuses nothing, not even in an app on the enforce list.
// Off lists no operation, so a router that read that as "not open to devices" would refuse every request.
func (s *ShadowPermissionsSuite) TestOffRefusesNothingInAnAppListedForEnforce() {
	s.enforcingApps(config.PermissionsOff, s.customerID())

	s.Equal(http.StatusOK, s.guestClient.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))
	events := s.guestClient.opens("/v1/agents/sessions/" + s.guestClient.createSession(CreateSessionRequest{}).Id + "/events")
	s.Require().NoError(events.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))
	s.Equal("call-1", s.await(events, "tool_approval_ignored")["tool_call_id"])
}

// Off stops the permission refusals only. On a node without a store, a token of kind authenticated with a minted
// guest's id still names a guest: taking it for a signed-in user would give a guest everything a signed-in user gets.
func (s *ShadowPermissionsSuite) TestOffLeavesAMintedGuestOfANodeWithoutAStoreAGuest() {
	s.permissionsMode = config.PermissionsOff
	other, _, sessions := s.otherNodeServingFrom(nil, nil, s.sealer, slog.New(slog.DiscardHandler))
	s.permissionsMode = config.PermissionsShadow
	var minted GuestUser
	s.Require().Equal(http.StatusCreated, s.anonymousClient.on(other).do(http.MethodPost, "/v1/agents/guests", nil, &minted))
	device := s.signedIn(auth.KindAuthenticated, minted.Id, user).on(other)

	s.Equal(http.StatusOK, device.do(http.MethodPost, "/v1/search", SearchRequest{Query: "anything"}, nil))
	opened := device.createSession(CreateSessionRequest{})
	held, ok := sessions.Get(opened.Id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "session %s is held on the other node", opened.Id)
	s.True(held.Spec().Caller.Guest)
}

// ShadowCountsSuite is a router in shadow that routes no search. It runs before the parallel
// suites, since other suites in shadow count a guest's tools and search in the same metric.
type ShadowCountsSuite struct {
	RouterSuite
}

func TestShadowCountsSuite(t *testing.T) {
	runSerialSuite(t, new(ShadowCountsSuite))
}

func (s *ShadowCountsSuite) SetupSuite() {
	s.permissionsMode = config.PermissionsShadow
	s.RouterSuite.SetupSuite()
}

func (s *ShadowCountsSuite) SetupTest() {
	s.useFixture("standard")
}

// A guest's carry-on keeps the tools it declared on an earlier carry-on, so they are not checked
// again. Checking them again would count the same tools at every carry-on of a backend's session.
func (s *ShadowCountsSuite) TestAGuestsToolsAreCountedOnlyOnTheCarryOnThatDeclaresThem() {
	guest := s.data.createGuest()
	opened := s.serverClient.actingFor(guest).createSession(CreateSessionRequest{})
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionRefuse, string(auth.KindGuest), string(permission.SessionTools))
	before := testutil.ToFloat64(counted)
	executor := SessionToolExecutorClient
	tools := []SessionTool{{Name: "lookup", Description: "looks it up", Executor: &executor}}

	for _, resumed := range []ResumeSessionRequest{{Tools: &tools}, {}} {
		s.endHere(opened.Id)
		status, payload := guest.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", resumed)
		s.Require().Equal(http.StatusOK, status, string(payload))
	}

	s.Equal(1.0, testutil.ToFloat64(counted)-before)
}

// A deployment that routes no search offers a guest no search tool, so there is nothing to take
// out. Counting it would show every guest session a search it never had.
func (s *ShadowCountsSuite) TestAGuestsSessionCountsNoSearch() {
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SearchRun))
	schedules := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.TaskManage))
	searches, scheduled := testutil.ToFloat64(counted), testutil.ToFloat64(schedules)

	s.guestClient.createSession(CreateSessionRequest{ConfigId: pointerTo(s.schedulingConfig())})

	s.Equal(0.0, testutil.ToFloat64(counted)-searches)
	s.Equal(1.0, testutil.ToFloat64(schedules)-scheduled, "the session's scheduling is still counted")
}

// videoConfig is an agent config that shows the agent the camera.
func (s *RouterSuite) videoConfig() string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Video: &SessionVideo{Source: pointerTo("camera")},
	}, &created))
	return created.Id
}

// visionConfig is an agent config with the built-in vision skill, which captures the camera.
func (s *RouterSuite) visionConfig() string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Skills: &[]string{"vision"},
	}, &created))
	return created.Id
}

// settingsResponses ask one question with each field that changes what the turn costs.
var settingsResponses = map[string]CreateResponseRequest{
	"reasoning_effort":  {Text: "Think it over.", ReasoningEffort: pointerTo("high")},
	"max_output_tokens": {Text: "Tell me everything.", MaxOutputTokens: pointerTo(100000)},
}

// fileResponse asks about a file that is no PDF. Past the permission check, the router refuses it as unreadable.
var fileResponse = CreateResponseRequest{RequestId: pointerTo("file-question"), Text: "What does it say?",
	Files: &[]FileSource{{Url: "data:application/pdf;base64,AAAA"}}}

// clipResponse asks about a recorded clip that is no video. Past the permission check, the router
// refuses it when it reads the clip.
var clipResponse = CreateResponseRequest{Text: "What happens here?", Videos: &[]VideoSource{{Url: "data:video/mp4;base64,AAAA"}}}

// voiceNote asks the agent a question in a voice note the stub transcriber can hear. A signed-in user's conversation
// is a personal one, which needs a request id.
func (s *RouterSuite) voiceNote(said string) CreateResponseRequest {
	note := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(wavOf(said+" "+s.utils.uuid()))
	return CreateResponseRequest{RequestId: pointerTo(s.utils.uuid()), Audio: &AudioSource{Url: note}}
}

// schedulingConfig is an agent config with the scheduling tools on, and search on by default.
func (s *RouterSuite) schedulingConfig() string {
	var created AgentConfig
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/configs", AgentConfigRequest{
		Name: "agent-" + s.utils.uuid(), Scheduling: &AgentScheduling{Enabled: pointerTo(true)},
	}, &created))
	return created.Id
}

// backendTool is a tool a backend declares on a session it opens.
var backendTool = SessionTool{Name: "refund", Description: "refunds an order"}

// backendOpened is a session a backend opened for guest.
type backendOpened struct {
	id    string
	guest *testClient
}

// backendSessionWithATool is a session the backend opened for guest with backendTool, ended here.
func (s *RouterSuite) backendSessionWithATool(guest *testClient) backendOpened {
	acting := s.serverClient.actingFor(guest)
	opened := acting.createSession(CreateSessionRequest{Tools: &[]SessionTool{backendTool}})
	s.endHere(opened.Id)
	return backendOpened{id: opened.Id, guest: guest}
}

// offTheRecord is a session in writing that keeps no conversation, so its turns are answered without Chat.
func offTheRecord() CreateSessionRequest {
	return CreateSessionRequest{Incognito: pointerTo(true), Llm: pointerTo("llm-flow")}
}

// readerKind is a caller kind with no permissions. No kind may read a session and not write to it yet,
// so it stands in for one in the tests of the frames that write.
const readerKind auth.Kind = "reader"

// applyAsAReader applies command to the session id as a reader's socket would, and returns the channel
// that its watcher is sent events on.
func (s *RouterSuite) applyAsAReader(id string, command watcherCommand) <-chan session.Event {
	held := s.heldSession(id)
	owner := session.Owner{CustomerID: s.customerID(), UserID: s.utils.uuid(), Kind: readerKind}
	seat := session.Seat{Owner: owner}
	watching, detach := held.WatchAs(seat)
	s.T().Cleanup(detach)
	var closing atomic.Bool
	s.router.applyCommand(s.T().Context(), held, seat, watching, routing.Caller{UserID: owner.UserID}, routing.Client{}, command, &closing)
	return watching
}

// refusedOnlyToTheSender opens a session that the backend runs for the guest, with one socket for the backend and one
// for the guest. The guest sends a tool_approval frame, which its kind may not send. Then the backend sends a respond.
// Three readers must get the reply with no error before it: the backend's socket, a second socket of the same guest,
// and a guest that reconnects from before the refusal. The guest client passed in picks the node that holds the
// guest's socket.
func (s *RouterSuite) refusedOnlyToTheSender(guest *testClient) {
	opened := s.serverClient.actingFor(s.guestClient).createSession(offTheRecord())
	backend := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	sender := guest.opens("/v1/agents/sessions/" + opened.Id + "/events?resumable=true")
	from, _ := s.await(sender, "resumed")["cursor"].(string)
	s.Require().NotEmpty(from)
	sameGuest := guest.opens("/v1/agents/sessions/" + opened.Id + "/events?resumable=true")
	s.await(sameGuest, "resumed")

	s.Require().NoError(sender.WriteJSON(map[string]any{"type": "tool_approval", "tool_call_id": "call-1", "allowed": true}))
	refused := s.await(sender, "error")
	s.Require().NoError(backend.WriteJSON(map[string]any{"type": "respond", "text": "hello"}))

	s.Equal(errcode.PermissionDenied, refused["code"])
	s.NotContains(refused, "cursor", "the refusal is kept for a reconnect")
	s.awaitWithoutError(backend, "responded")
	s.awaitWithoutError(sameGuest, "responded")
	reconnected := guest.opens("/v1/agents/sessions/" + opened.Id + "/events?cursor=" + url.QueryEscape(from))
	s.awaitWithoutError(reconnected, "responded")
}

// refusedTo waits for the error a watcher is sent, read as its socket would read it.
func (s *RouterSuite) refusedTo(watching <-chan session.Event) map[string]any {
	deadline := time.After(settleFor)
	for {
		select {
		case event, open := <-watching:
			s.Require().True(open, "the watcher was closed before an error arrived")
			rendered, ok := toSessionFrame(event)
			if !ok || rendered["type"] != "error" {
				continue
			}
			encoded, err := json.Marshal(rendered)
			s.Require().NoError(err)
			var refused map[string]any
			s.Require().NoError(json.Unmarshal(encoded, &refused))
			return refused
		case <-deadline:
			s.Require().FailNow("no error arrived")
		}
	}
}

// heldSession is the session the suite's router holds under id.
func (s *RouterSuite) heldSession(id string) *session.Session {
	held, ok := s.manager.Get(id, session.Owner{CustomerID: s.customerID(), Kind: auth.KindServer})
	s.Require().True(ok, "session %s is held here", id)
	return held
}

// A backend that continues a device's ended session gets the same features in both cases. When the
// session was stopped through the API, the router reads it from the database. When it ended in this
// process, the router still holds it in memory.
func (s *PermissionsSuite) TestABackendCarryingOnADevicesSessionGetsTheSameFeaturesOnBothPaths() {
	configID := s.schedulingConfig()
	for name, device := range map[string]*testClient{"guest": s.guestClient, "anonymous": s.anonymousClient} {
		backend := s.serverClient.actingFor(device)
		fromRow := device.createSession(CreateSessionRequest{ConfigId: &configID})
		device.stopSession(fromRow.Id)
		fromMemory := device.createSession(CreateSessionRequest{ConfigId: &configID})
		s.endHere(fromMemory.Id)

		for _, id := range []string{fromRow.Id, fromMemory.Id} {
			s.Require().Equal(http.StatusOK, backend.do(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", ResumeSessionRequest{}, nil))
			carried := s.heldSession(id)
			s.Contains(carried.Tools(), "search", "%s %s", name, id)
			s.True(carried.Spec().Scheduling.Enabled, "%s %s", name, id)
		}
	}
}

// A session with no agent config has the default search, and a guest's session loses it. A backend
// that continues the session gets the search back in both cases, even though there is no config to read.
func (s *PermissionsSuite) TestABackendCarryingOnAGuestsSessionOfNoConfigGetsTheSearchOnBothPaths() {
	backend := s.serverClient.actingFor(s.guestClient)
	fromRow := s.guestClient.createSession(CreateSessionRequest{})
	s.guestClient.stopSession(fromRow.Id)
	fromMemory := s.guestClient.createSession(CreateSessionRequest{})
	s.endHere(fromMemory.Id)

	for _, id := range []string{fromRow.Id, fromMemory.Id} {
		s.Require().Equal(http.StatusOK, backend.do(http.MethodPost, "/v1/agents/sessions/"+id+"/resume", ResumeSessionRequest{}, nil))
		s.Contains(s.heldSession(id).Tools(), "search", id)
	}
}

// When the config of a guest's session was deleted, a backend can still continue the session that
// ended here. There is no config to give back the features from, so it keeps the guest's features
// and the router logs why, once a minute. The guest's own continue reads no config, so it logs nothing.
func (s *PermissionsSuite) TestABackendContinuingAGuestsSessionOfADeletedConfigKeepsTheGuestsFeatures() {
	configID := s.schedulingConfig()
	backend := s.serverClient.actingFor(s.guestClient)
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+configID, nil, nil))
	s.forgetUnreadConfigLogs()
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusOK, s.guestClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
	s.Empty(unreadConfigLines(s.logged, opened.Id), "the guest's continue")

	for range 2 {
		s.endHere(opened.Id)
		status, payload := backend.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

		s.Require().Equal(http.StatusOK, status, string(payload))
		s.NotContains(s.heldSession(opened.Id).Tools(), "search")
		s.False(s.heldSession(opened.Id).Spec().Scheduling.Enabled)
	}
	s.Len(unreadConfigLines(s.logged, opened.Id), 1)
}

// forgetUnreadConfigLogs lets the next unread config log at once. The tests of the suite share
// one app, so a line an earlier test logged would hold back the next one for a minute.
func (s *PermissionsSuite) forgetUnreadConfigLogs() {
	s.router.restoreLogs = quota.Throttle{}
}

// unreadConfigLines are the lines logged when the session id could not read its config for a backend.
func unreadConfigLines(log *lockedLog, id string) []string {
	var logged []string
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, "could not read a session's config, so its backend gets the features a device had") &&
			strings.Contains(line, "session="+id+" ") {
			logged = append(logged, line)
		}
	}
	return logged
}

// Control: a device that continues its session is checked again in full. It reads no config, so it
// still works when the config is gone.
func (s *PermissionsSuite) TestAGuestCarryingOnItsSessionOfADeletedConfigIsLetIn() {
	configID := s.schedulingConfig()
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+configID, nil, nil))

	status, payload := s.guestClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

	s.Equal(http.StatusOK, status, string(payload))
	s.NotContains(s.heldSession(opened.Id).Tools(), "search")
}

// Control: nothing was taken out of a backend's own session. When the backend continues or forks it,
// the router reads no config, so it still works when the config is gone and logs nothing.
func (s *PermissionsSuite) TestABackendCarryingOnItsOwnSessionOfADeletedConfigIsLetIn() {
	configID := s.schedulingConfig()
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+configID, nil, nil))
	s.forgetUnreadConfigLogs()

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

	s.Equal(http.StatusOK, status, string(payload))
	s.Contains(s.heldSession(opened.Id).Tools(), "search")
	s.Empty(unreadConfigLines(s.logged, opened.Id), "the continue")

	s.endHere(opened.Id)
	var forked Session
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{}, &forked))
	s.Contains(s.heldSession(forked.Id).Tools(), "search")
	s.Empty(unreadConfigLines(s.logged, opened.Id), "the fork")
}

// Control: a device that continues its own session that ended here still loses the features. When the
// backend continued the session in between, the device does not get the backend's features.
func (s *PermissionsSuite) TestADeviceCarryingOnItsSessionEndedHereStillLosesTheFeatures() {
	configID := s.schedulingConfig()
	for name, device := range map[string]*testClient{"guest": s.guestClient, "anonymous": s.anonymousClient} {
		opened := device.createSession(CreateSessionRequest{ConfigId: &configID})
		s.endHere(opened.Id)
		s.Require().Equal(http.StatusOK, device.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
		s.NotContains(s.heldSession(opened.Id).Tools(), "search", name)
		s.False(s.heldSession(opened.Id).Spec().Scheduling.Enabled, name)

		s.endHere(opened.Id)
		s.Require().Equal(http.StatusOK, s.serverClient.actingFor(device).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
		s.Contains(s.heldSession(opened.Id).Tools(), "search", name)

		s.endHere(opened.Id)
		s.Require().Equal(http.StatusOK, device.do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
		s.NotContains(s.heldSession(opened.Id).Tools(), "search", name+" after the backend")
		s.False(s.heldSession(opened.Id).Spec().Scheduling.Enabled, name+" after the backend")
	}
}

// A backend that continues a guest's session gets the config's video as the config has it now. When
// the guest continues the session after that, the video is still the config's, so it is taken out
// again and not refused as one the guest asked for.
func (s *PermissionsSuite) TestAGuestContinuingAfterItsBackendGotAnEditedVideoBackIsLetIn() {
	configID := s.videoConfig()
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPatch, "/v1/agents/configs/"+configID,
		map[string]any{"video": map[string]any{"source": "screen"}}, nil))

	s.Require().Equal(http.StatusOK, s.serverClient.actingFor(s.guestClient).do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{}, nil))
	s.Equal("screen", s.heldSession(opened.Id).Spec().VideoSource)
	s.endHere(opened.Id)
	status, payload := s.guestClient.call(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/resume", ResumeSessionRequest{})

	s.Require().Equal(http.StatusOK, status, string(payload))
	s.Empty(s.heldSession(opened.Id).Spec().VideoSource)
}

// A backend that forks a guest's session gets the config's features, whether this process still
// holds the session or the fork is made from its row. The guest's own fork still loses them.
func (s *PermissionsSuite) TestABackendForkingAGuestsSessionGetsTheSameFeaturesOnBothPaths() {
	configID := s.schedulingConfig()
	fromRow := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.guestClient.stopSession(fromRow.Id)
	fromMemory := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.endHere(fromMemory.Id)

	for _, id := range []string{fromRow.Id, fromMemory.Id} {
		var byBackend, byGuest Session
		s.Require().Equal(http.StatusCreated, s.serverClient.actingFor(s.guestClient).do(http.MethodPost,
			"/v1/agents/sessions/"+id+"/fork", ForkSessionRequest{}, &byBackend))
		s.Require().Equal(http.StatusCreated, s.guestClient.do(http.MethodPost,
			"/v1/agents/sessions/"+id+"/fork", ForkSessionRequest{}, &byGuest))

		s.Contains(s.heldSession(byBackend.Id).Tools(), "search", id)
		s.True(s.heldSession(byBackend.Id).Spec().Scheduling.Enabled, id)
		s.NotContains(s.heldSession(byGuest.Id).Tools(), "search", id)
		s.False(s.heldSession(byGuest.Id).Spec().Scheduling.Enabled, id)
	}
}

// A backend can still fork a guest's session whose config was deleted. With no config to read, the
// fork keeps the guest's features.
func (s *PermissionsSuite) TestABackendForkingAGuestsSessionOfADeletedConfigKeepsTheGuestsFeatures() {
	configID := s.schedulingConfig()
	opened := s.guestClient.createSession(CreateSessionRequest{ConfigId: &configID})
	s.endHere(opened.Id)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodDelete, "/v1/agents/configs/"+configID, nil, nil))
	s.forgetUnreadConfigLogs()

	var forked Session
	status := s.serverClient.actingFor(s.guestClient).do(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/fork", ForkSessionRequest{}, &forked)

	s.Require().Equal(http.StatusCreated, status)
	s.NotContains(s.heldSession(forked.Id).Tools(), "search")
	s.Len(unreadConfigLines(s.logged, opened.Id), 1)
}
