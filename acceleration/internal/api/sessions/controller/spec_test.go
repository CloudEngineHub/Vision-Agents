package controller

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/api/reqctx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type SpecSuite struct {
	suite.Suite
}

func TestSpecSuite(t *testing.T) {
	suite.Run(t, new(SpecSuite))
}

func backendIdentity(appID string) reqctx.Identity {
	return reqctx.Identity{AppID: appID, Kind: auth.KindServer, ServerSide: true}
}

func deviceIdentity(kind auth.Kind, userID string) reqctx.Identity {
	return reqctx.Identity{
		AppID:  "app",
		Caller: routing.Caller{UserID: userID},
		Kind:   kind,
	}
}

// A field read into the wrong place, or not at all, would open the session as something its caller did not ask for.
func (s *SpecSuite) TestEveryFieldOfTheRequestReachesTheSession() {
	said := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	s.Equal(session.Spec{Origin: session.OriginOf(false, auth.KindServer),

		ID: "id", CustomerID: "app", CallType: "default", CallID: "call", Team: "sales", PersistConversation: true,
		ConversationID: "agent:held", Incognito: true, Instructions: "be brief", NoUI: true, Title: "title", Description: "about",
		History:       []conversation.HistoryLine{{Role: "user", Text: "hello", Name: "Ann", At: said}},
		Custom:        map[string]any{"order": "42"},
		ResumeHistory: store.ResumeHistory{MaxMessages: 3}, FloorControl: store.FloorControl{Model: "flow-controller"},
		ModelOverwrites: store.ModelOverwrites{LLM: "over/llm"}, Timezone: "Europe/Amsterdam",
		UserID: "user", UserName: "Name", AgentID: "agent", Greeting: "Hi", VaryGreeting: true, Navigating: true,
		LLMTarget: "llm", STTTarget: "stt", TTSTarget: "tts", STSTarget: "sts", SearchTarget: "search", Voice: "voice",
		MaxTokens: 11, ToolTimeoutMs: 12, MaxToolRounds: 13, Backchannel: true, MinConfidence: 0.5,
		LanguageHints: []string{"nl"}, Keyterms: []string{"Stream"},
		ConnectorSelections: []session.ConnectorSelection{{Name: "crm", ConnectionID: "connection"}},
		ReturnURL:           "https://example.com/back", Tags: routing.Tags{"cost": "x"},
		Memory:      session.MemorySpec{UserID: "remembered", AppID: "deployment", Filter: map[string]string{"k": "v"}},
		Phone:       &session.PhoneSpec{Number: "+1", Vendor: "telnyx", VendorCallID: "leg"},
		Voicemail:   &session.VoicemailPlan{Message: "call back"},
		VideoSource: "camera", VideoMaxFrames: 2,
		Tools:      []harness.Tool{{Name: "lookup"}},
		CallerKind: auth.KindServer,
	}, NewSessionSpec(payload.CreateSessionRequest{
		Id: new("id"), Call: &payload.SessionCall{Type: "default", Id: "call"}, StartVoice: new(true), Team: new("sales"),
		LegacyConversationId: new("agent:held"), Incognito: new(true), Instructions: new("be brief"), Ui: new(false),
		Title: new("title"), Description: new("about"),
		History:       &[]schema.HistoryMessage{{Role: "user", Text: "hello", Name: new("Ann"), CreatedAt: &said}},
		Custom:        &map[string]any{"order": "42"},
		ResumeHistory: &schema.ResumeHistory{MaxMessages: new(3)}, FloorControl: &schema.FloorControl{Model: new("flow-controller")},
		ModelOverwrites: &schema.ModelOverwrites{Llm: new("over/llm")}, Timezone: new(" Europe/Amsterdam "),
		UserId: new("user"), UserName: new("Name"), AgentId: new("agent"), Navigating: new(true),
		Greeting: &schema.Greeting{Text: "Hi", Mode: new(schema.GreetingMode(store.GreetingVariation))},
		Llm:      new("llm"), Stt: new("stt"), Tts: new("tts"), Sts: new("sts"), Search: new("search"), Voice: new("voice"),
		MaxTokens: new(11), ToolTimeoutMs: new(12), MaxToolRounds: new(13), Backchannel: new(true), MinConfidence: new(0.5),
		Languages: &[]string{"nl"}, Keyterms: &[]string{"Stream"},
		ConnectorBindings: &[]payload.SessionConnectorBinding{{Name: "crm", ConnectionId: "connection"}},
		ReturnUrl:         new("https://example.com/back"), Tags: &map[string]string{"cost": "x"},
		Memory: &payload.SessionMemory{
			Enabled: true, UserId: new("remembered"), AppId: new("deployment"), Filter: &map[string]string{"k": "v"},
		},
		Phone: &payload.SessionPhone{Number: "+1", Vendor: new("telnyx"), VendorCallId: new("leg"), Voicemail: &payload.SessionVoicemail{
			Action: payload.VoicemailActionLeaveMessage, Message: new("call back"),
		}},
		Video: &schema.SessionVideo{Source: new("camera"), MaxFrames: new(2)},
		Tools: &[]payload.SessionTool{{Name: "lookup"}},
	}, backendIdentity("app"), nil))
}

// A field the request leaves out is the config's, so writing an empty one over it would lose what the config says.
func (s *SpecSuite) TestARequestThatSaysNothingLeavesTheConfigAsItIs() {
	config := store.AgentConfig{
		CustomerID: "another app", ID: "cfg_1", Name: "docs", Instructions: "be brief", Greeting: "Hi", Keyterms: []string{"Stream"},
		Tags: map[string]string{"cost": "x"}, Models: store.AgentModels{LLM: "llm", STT: "stt", TTS: "tts", STS: "sts", Search: "search", Voice: "voice"},
		Identity: store.AgentIdentity{AgentID: "support", UserID: "support-bot", UserName: "Support"},
	}

	want := session.FromConfig(config)
	want.CustomerID, want.Text, want.PersistConversation, want.CallerKind, want.Origin = "app", true, true, auth.KindServer, session.OriginBackend
	want.AgentID, want.AgentIDName, want.UserID, want.UserName = "support", "Support", "support-bot", "Support"
	s.Equal(want, NewSessionSpec(payload.CreateSessionRequest{Instructions: new(""), Ui: new(true)}, backendIdentity("app"), &config))
}

// A cost label dropped from either side would leave that spend out of the bill it belongs to.
func (s *SpecSuite) TestTheTagsOfARequestAreAddedToTheConfigs() {
	config := store.AgentConfig{Tags: map[string]string{"agent": "docs", "cost": "x"}}

	s.Equal(routing.Tags{"agent": "docs", "cost": "y", "call": "c"},
		NewSessionSpec(payload.CreateSessionRequest{Tags: &map[string]string{"cost": "y", "call": "c"}}, backendIdentity("app"), &config).Tags)
}

// A phone call held in writing would be a call on which nobody speaks.
func (s *SpecSuite) TestAPhoneSessionSpeaksFromTheStart() {
	s.False(NewSessionSpec(payload.CreateSessionRequest{Phone: &payload.SessionPhone{Number: "+1"}}, backendIdentity("app"), nil).Text)
	s.False(NewSessionSpec(payload.CreateSessionRequest{StartVoice: new(true)}, backendIdentity("app"), nil).Text)
	s.True(NewSessionSpec(payload.CreateSessionRequest{StartVoice: new(false)}, backendIdentity("app"), nil).Text)
}

// A plan to hang up that kept its message would have it spoken to an answering machine.
func (s *SpecSuite) TestAVoicemailPlanToHangUpHasNoMessage() {
	spec := NewSessionSpec(payload.CreateSessionRequest{Phone: &payload.SessionPhone{Voicemail: &payload.SessionVoicemail{
		Action: payload.VoicemailActionHangUp, Message: new("call back"),
	}}}, backendIdentity("app"), nil)

	s.Equal(&session.VoicemailPlan{}, spec.Voicemail)
}

// A config's identity fills in only what the request left to it.
func (s *SpecSuite) TestASessionTakesTheConfigsIdentityWhereTheRequestNamedNone() {
	config := store.AgentIdentity{AgentID: "support", UserID: "support-bot", UserName: "Support"}
	for name, c := range map[string]struct {
		asked, want session.Spec
	}{
		"nothing named": {
			asked: session.Spec{Origin: session.OriginBackend},
			want:  session.Spec{Origin: session.OriginBackend, AgentID: "support", AgentIDName: "Support", UserID: "support-bot", UserName: "Support"},
		},
		"the defaults named": {
			asked: session.Spec{Origin: session.OriginBackend, UserID: session.DefaultUserID, UserName: session.DefaultUserName},
			want:  session.Spec{Origin: session.OriginBackend, AgentID: "support", AgentIDName: "Support", UserID: "support-bot", UserName: "Support"},
		},
		"its own named": {
			asked: session.Spec{Origin: session.OriginBackend, AgentID: "own", UserID: "alice", UserName: "Own"},
			want:  session.Spec{Origin: session.OriginBackend, AgentID: "own", UserID: "alice", UserName: "Own"},
		},
		"carrying on a conversation": {
			asked: session.Spec{Origin: session.OriginBackend, ConversationID: "agent:held"},
			want:  session.Spec{Origin: session.OriginBackend, ConversationID: "agent:held", UserID: "support-bot", UserName: "Support"},
		},
		"incognito": {
			asked: session.Spec{Origin: session.OriginBackend, Incognito: true},
			want:  session.Spec{Origin: session.OriginBackend, Incognito: true, UserID: "support-bot", UserName: "Support"},
		},
	} {
		spec := c.asked
		identifyAs(&spec, config)

		s.Equal(c.want, spec, name)
	}
}

// Each field of the identity stands alone: one the config leaves empty leaves the session as it was.
func (s *SpecSuite) TestAConfigsIdentityFieldLeftEmptyNamesNothing() {
	for name, c := range map[string]struct {
		identity store.AgentIdentity
		want     session.Spec
	}{
		"none":         {want: session.Spec{Origin: session.OriginBackend, UserID: session.DefaultUserID, UserName: session.DefaultUserName}},
		"agent id":     {identity: store.AgentIdentity{AgentID: "support"}, want: session.Spec{Origin: session.OriginBackend, AgentID: "support", UserID: session.DefaultUserID, UserName: session.DefaultUserName}},
		"user id":      {identity: store.AgentIdentity{UserID: "support-bot"}, want: session.Spec{Origin: session.OriginBackend, UserID: "support-bot", UserName: session.DefaultUserName}},
		"display name": {identity: store.AgentIdentity{UserName: "Support"}, want: session.Spec{Origin: session.OriginBackend, UserID: session.DefaultUserID, UserName: "Support"}},
	} {
		spec := session.Spec{Origin: session.OriginBackend, UserID: session.DefaultUserID, UserName: session.DefaultUserName}
		identifyAs(&spec, c.identity)

		s.Equal(c.want, spec, name)
	}
}

// An agent id overwritten here would replace the one the config's identity gave a device's voice session.
func (s *SpecSuite) TestADevicesVoiceSessionKeepsAnAgentIDItAlreadyHas() {
	cfg := &store.AgentConfig{Identity: store.AgentIdentity{AgentID: "support"}}
	spec := NewSessionSpec(payload.CreateSessionRequest{Id: new("bob"), StartVoice: new(true)}, deviceIdentity(auth.KindAuthenticated, "alice"), cfg)

	s.Equal("support", spec.AgentID)
}

// A missing check here would key a device's voice session under its call id, which the device chose.
func (s *SpecSuite) TestOnlyADevicesVoiceSessionIsGivenAnAgentID() {
	req := payload.CreateSessionRequest{Id: new("bob"), StartVoice: new(true)}
	device := NewSessionSpec(req, deviceIdentity(auth.KindAuthenticated, "alice"), nil)
	backend := NewSessionSpec(req, backendIdentity("app"), nil)

	s.NotEmpty(device.AgentID)
	s.NotEqual("bob", device.AgentID)
	s.Empty(backend.AgentID)
}

// A direct audio-socket session always carries voice and gets a fresh device agent id even without start_voice.
func (s *SpecSuite) TestWithAudioEdgeEnforcesVoiceAndDeviceAgentID() {
	device := NewSessionSpec(payload.CreateSessionRequest{Id: new("bob")}, deviceIdentity(auth.KindAuthenticated, "alice"), nil, WithAudioEdge(nil))

	s.False(device.Text)
	s.NotEmpty(device.AgentID)
	s.NotEqual("bob", device.AgentID)
}

// A field written to the wrong place would change what the model is offered, or what the user is asked to approve.
func (s *SpecSuite) TestEveryFieldOfADeclaredToolReachesTheSession() {
	s.Equal(harness.Tool{
		Name: "share", Description: "Share a place", DisplayTitle: "Sharing", Interruptible: true, Client: true,
		Timeout: 1500 * time.Millisecond, Parameters: map[string]any{"type": "object"},
		Approval: &harness.ToolApproval{
			Title: "Share it?", Message: "Only the city.", ReasonArgument: "purpose", AllowTitle: "Yes", DeclineTitle: "No",
		},
	}, ToHarnessTool(payload.SessionTool{
		Name: "share", Description: "Share a place", DisplayTitle: new("Sharing"), Interruptible: new(true),
		Executor: new(payload.SessionToolExecutorClient), TimeoutMs: new(1500),
		Parameters: &map[string]any{"type": "object"},
		Approval: &payload.SessionToolApproval{
			Title: "Share it?", Message: new("Only the city."), ReasonArgument: new("purpose"),
			AllowTitle: new("Yes"), DeclineTitle: new("No"),
		},
	}))
}

// A missing check would fail on a nil pointer, or run a backend's tool on the device.
func (s *SpecSuite) TestAToolSaysNothingItsCallerLeftOut() {
	s.Equal(harness.Tool{Name: "lookup"}, ToHarnessTool(payload.SessionTool{Name: "lookup"}))
	s.Equal(harness.Tool{Name: "lookup"}, ToHarnessTool(payload.SessionTool{
		Name: "lookup", Executor: new(payload.SessionToolExecutorServer),
	}))
}

// Dropping an approval with no title would run every call of the tool without asking anyone.
func (s *SpecSuite) TestAnApprovalWithNoTitleStillHoldsTheTool() {
	declared := ToHarnessTool(payload.SessionTool{
		Name: "lookup", Approval: &payload.SessionToolApproval{Message: new("No title")},
	})

	s.Equal(&harness.ToolApproval{Message: "No title"}, declared.Approval)
	s.Equal("lookup", declared.ApprovalTitle(), "the question is the name of the tool")
}

// An overwrite read into the wrong field would run the session on a model the caller did not name for it.
func (s *SpecSuite) TestEveryModelOverwriteIsReadIntoItsOwnField() {
	s.Equal(store.ModelOverwrites{
		LLM: "l/l", STT: "s/s", TTS: "t/t", STS: "ss/ss", Search: "se/se", Thinking: "high", Verbosity: "low",
		Temperature: new(0.2), MaxOutputTokens: new(64),
	}, ToStoreModelOverwrites(schema.ModelOverwrites{
		Llm: new("l/l"), Stt: new("s/s"), Tts: new("t/t"), Sts: new("ss/ss"), Search: new("se/se"),
		Thinking: new(schema.ModelOverwritesThinkingHigh), Verbosity: new(schema.ModelOverwritesVerbosityLow),
		Temperature: new(0.2), MaxOutputTokens: new(64),
	}))
}

// An overwrite left out would fail on a nil pointer.
func (s *SpecSuite) TestAModelOverwriteLeftOutIsEmpty() {
	s.Equal(store.ModelOverwrites{}, ToStoreModelOverwrites(schema.ModelOverwrites{}))
}

// resolvedMemory builds a spec for identity with memory and returns its MemorySpec.
func (s *SpecSuite) resolvedMemory(identity reqctx.Identity, memory *payload.SessionMemory) session.MemorySpec {
	return NewSessionSpec(payload.CreateSessionRequest{Memory: memory}, identity, nil).Memory
}

// A device's memory is the user's in its token, and what else it sends about memory is kept.
func (s *SpecSuite) TestADeviceRemembersUnderTheUserOfItsToken() {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest} {
		for _, sent := range []*payload.SessionMemory{
			{Enabled: true}, {Enabled: true, AppId: new("web"), Filter: &map[string]string{"team": "a"}},
		} {
			memory := s.resolvedMemory(deviceIdentity(kind, "alice"), sent)

			s.Equal(session.MemorySpec{UserID: "alice", AppID: schema.Value(sent.AppId), Filter: schema.Value(sent.Filter)},
				memory, kind)
		}
	}
}

// A device that turns memory off gets none, whatever else it sends about memory.
func (s *SpecSuite) TestADeviceWithMemoryOffRemembersNothing() {
	s.Zero(s.resolvedMemory(deviceIdentity(auth.KindAuthenticated, "alice"),
		&payload.SessionMemory{AppId: new("web"), Filter: &map[string]string{"team": "a"}}))
}

// A user id Stream keeps for itself is refused as memory.user_id, so the same id taken from a token owns no memories.
func (s *SpecSuite) TestADeviceGoingByAReservedUserIdRemembersNothing() {
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest} {
		s.Empty(s.resolvedMemory(deviceIdentity(kind, "!anon"), &payload.SessionMemory{Enabled: true}).UserID, kind)
	}
}

// A device that asks for no memory gets none, since a session that remembers bills the memory store.
func (s *SpecSuite) TestADeviceThatSendsNoMemoryRemembersNothing() {
	s.Zero(s.resolvedMemory(deviceIdentity(auth.KindAuthenticated, "alice"), nil))
}

// An anonymous caller's name is a claim nobody checked, so memories kept under it could be anybody's.
func (s *SpecSuite) TestAnAnonymousCallerRemembersNothing() {
	s.Empty(s.resolvedMemory(deviceIdentity(auth.KindAnonymous, "bob"), &payload.SessionMemory{Enabled: true}).UserID)
}

// A backend names whose memories a session reads, and acting for a user does not change that. With enabled false
// there is no memory, whoever the backend names.
func (s *SpecSuite) TestABackendRemembersUnderTheUserItNames() {
	backend := backendIdentity("app")
	actingForAlice := reqctx.Identity{
		AppID:      "app",
		Caller:     routing.Caller{UserID: "alice", ServerSide: true},
		Kind:       auth.KindServer,
		ServerSide: true,
	}

	for name, id := range map[string]reqctx.Identity{"for itself": backend, "for alice": actingForAlice} {
		s.Equal("bob", s.resolvedMemory(id, &payload.SessionMemory{Enabled: true, UserId: new("bob")}).UserID, name)
		s.Zero(s.resolvedMemory(id, &payload.SessionMemory{UserId: new("bob")}), name)
	}
}
