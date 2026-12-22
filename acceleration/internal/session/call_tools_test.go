package session

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

func TestCallTools(t *testing.T) {
	suite.Run(t, new(CallToolsSuite))
}

type CallToolsSuite struct {
	suite.Suite
	builtin []harness.Tool
}

func (s *CallToolsSuite) SetupTest() {
	tools, err := harness.DefaultTools()
	s.Require().NoError(err)
	s.builtin = tools.Tools
}

func (s *CallToolsSuite) offered(spec Spec) []string {
	var names []string
	for _, tool := range spec.callTools(s.builtin, spec.keepsDialOut(true)) {
		names = append(names, tool.Name)
	}
	return names
}

func (s *CallToolsSuite) TestAPhoneSessionOnAConfigWithoutCallsOffersTransferAndPress() {
	names := s.offered(FromConfig(store.AgentConfig{ID: "cfg-1"}))

	s.Contains(names, "transfer")
	s.Contains(names, "press")
}

// A backend's session with no config keeps the built-in transfer and press, as it always has.
func (s *CallToolsSuite) TestABackendsSessionWithoutAConfigOffersTransferAndPress() {
	names := s.offered(Spec{Origin: OriginOf(routing.Caller{UserID: "alice", ServerSide: true}.ServerSide, auth.KindServer), Caller: routing.Caller{UserID: "alice", ServerSide: true}, CallerKind: auth.KindServer})

	s.Contains(names, "transfer")
	s.Contains(names, "press")
}

// A device's session with no config has nobody who chose to let the agent dial out.
func (s *CallToolsSuite) TestADevicesSessionWithoutAConfigIsNotOfferedTransferOrPress() {
	s.T().Setenv(deviceToolsSwitch.Env, "true")
	for _, kind := range []auth.Kind{auth.KindAuthenticated, auth.KindGuest, auth.KindAnonymous} {
		names := s.offered(Spec{Origin: OriginOf(routing.Caller{UserID: "alice"}.ServerSide, kind), Caller: routing.Caller{UserID: "alice"}, CallerKind: kind})

		s.NotContains(names, "transfer", kind)
		s.NotContains(names, "press", kind)
	}
}

// Until its switch is on, a device's session with no config is offered both, as before.
func (s *CallToolsSuite) TestWithTheSwitchOffADevicesSessionWithoutAConfigKeepsTransferAndPress() {
	names := s.offered(Spec{Origin: OriginOf(routing.Caller{UserID: "alice"}.ServerSide, auth.KindAuthenticated), Caller: routing.Caller{UserID: "alice"}, CallerKind: auth.KindAuthenticated})

	s.Contains(names, "transfer")
	s.Contains(names, "press")
}

func (s *CallToolsSuite) TestAPhoneSessionWithTransferOffIsNotOfferedTransfer() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Transfer: &store.TransferSettings{Enabled: false}}}

	names := s.offered(FromConfig(config))

	s.NotContains(names, "transfer")
	s.Contains(names, "press")
}

func (s *CallToolsSuite) TestAPhoneSessionWithPressOffIsNotOfferedPress() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Press: &store.PressSettings{Enabled: false}}}

	names := s.offered(FromConfig(config))

	s.NotContains(names, "press")
	s.Contains(names, "transfer")
}

func (s *CallToolsSuite) TestASessionWithoutAConfigKeepsTodaysTools() {
	spec := Spec{Origin: OriginBackend, Calls: store.AgentCalls{
		Transfer: &store.TransferSettings{Enabled: false},
		Press:    &store.PressSettings{Enabled: false},
	}}

	names := s.offered(spec)

	s.Contains(names, "transfer")
	s.Contains(names, "press")
	s.Empty(spec.destinations())
}

func (s *CallToolsSuite) TestAPhoneSessionWithDestinationsOffersThemByName() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Transfer: &store.TransferSettings{
		Enabled: true,
		Destinations: []store.TransferDestination{
			{Name: "billing", Number: "+15551230001", When: "a payment question", Warm: true},
			{Name: "support", Number: "+15551230002"},
		},
	}}}

	spec := FromConfig(config)
	spec.Origin = OriginBackend

	s.Contains(s.offered(spec), "transfer")
	s.Equal([]agent.Destination{
		{Name: "billing", Number: "+15551230001", When: "a payment question", Warm: true},
		{Name: "support", Number: "+15551230002"},
	}, spec.destinations())
}

func (s *CallToolsSuite) TestAPhoneSessionOffersTheSipDestinationsBesideTheNumbers() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Transfer: &store.TransferSettings{
		Enabled:         true,
		Destinations:    []store.TransferDestination{{Name: "billing", Number: "+15551230001"}},
		SipDestinations: []store.SipTransferDestination{{Name: "queue", SipURI: "sips:queue@pbx.example.com", When: "it is broken", Warm: true}},
	}}}

	spec := FromConfig(config)
	spec.Origin = OriginBackend

	s.Equal([]agent.Destination{
		{Name: "billing", Number: "+15551230001"},
		{Name: "queue", SipURI: "sips:queue@pbx.example.com", When: "it is broken", Warm: true},
	}, spec.destinations())
}

func (s *CallToolsSuite) TestASessionsOwnTransferIgnoresTheConfigsDestinations() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Transfer: &store.TransferSettings{
		Enabled:      true,
		Destinations: []store.TransferDestination{{Name: "billing", Number: "+15551230001"}},
	}}}
	spec := FromConfig(config)
	spec.Origin = OriginBackend
	spec.Tools = []harness.Tool{{Name: "transfer", Description: "the caller's own"}}

	s.Empty(spec.destinations())
}

func (s *CallToolsSuite) TestDestinationsOfATransferTurnedOffAreNotOffered() {
	config := store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{Transfer: &store.TransferSettings{
		Enabled:      false,
		Destinations: []store.TransferDestination{{Name: "billing", Number: "+15551230001"}},
	}}}

	s.Empty(FromConfig(config).destinations())
}

// endsCalls is a config's calls settings with end_call on.
func endsCalls() store.AgentCalls {
	return store.AgentCalls{EndCall: &store.EndCallSettings{Enabled: true}}
}

// hangingUp has sessions act in a Stream app served by the returned server, with a model
// that says goodbye and calls end_call on its first turn.
func (s *SessionSuite) hangingUp() *chattest.Server {
	server := chattest.NewServer(s.T())
	s.apps = streamapp.NewClients(streamapp.NewStatic(map[string]streamapp.Identity{
		"acme": {CustomerID: "acme", StreamApp: 1, APIKey: "acme-key", Secret: streamapp.NewSecret("acme-secret"), BaseURL: server.URL},
	}, streamapp.NewDeployment(streamapp.DeploymentOptions{APIKey: "deploy-key", Secret: "deploy-secret"})), streamapp.ClientsOptions{})
	s.manages()
	s.model.reply = "Goodbye."
	s.model.calls = []llm.ToolCall{{ID: "call-1", Name: "end_call", Arguments: "{}"}}
	return server
}

// hangsUp has the caller take their leave and waits for the agent to hang up on them.
func (s *SessionSuite) hangsUp(created *Session) {
	s.Contains(offered(created), "end_call")
	s.hears(created)
	s.says(created, "that is all, thanks")
	s.eventually(func() bool {
		return created.State() == Ended && !s.manager.Running(created.Spec().CustomerID, created.ID())
	}, "the agent hung up and the session was not closed")
	s.Equal(EndAgentHangup, created.EndReason())
}

// endedCalls is every call the server was asked to end for everybody.
func endedCalls(server *chattest.Server) []string {
	var ended []string
	for _, request := range server.Requests("acme-key") {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Path, "/mark_ended") {
			parts := strings.Split(request.Path, "/")
			ended = append(ended, parts[len(parts)-3]+":"+parts[len(parts)-2])
		}
	}
	return ended
}

func offered(created *Session) []string {
	var names []string
	for _, tool := range created.ToolDefinitions() {
		names = append(names, tool.Name)
	}
	return names
}

// joinsOwnCall creates a voice session that names no call, so joining creates agent:<ID>.
func (s *SessionSuite) joinsOwnCall(spec Spec) *Session {
	spec.CustomerID = "acme"
	spec.LLMTarget, spec.STTTarget, spec.TTSTarget = "en-low-latency", "en-low-latency", "en-low-latency"
	created, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	return created
}

func (s *SessionSuite) TestAnAgentThatHangsUpEndsTheWebCallItCreated() {
	server := s.hangingUp()
	created := s.joinsOwnCall(Spec{Origin: OriginBackend, ID: "session-1", ConfigID: "cfg-1", Calls: endsCalls()})

	s.hangsUp(created)

	s.Equal([]string{"agent:session-1"}, endedCalls(server), "the call joining created was left running")
}

func (s *SessionSuite) TestAnAgentThatHangsUpOnANamedCallOnlyLeaves() {
	server := s.hangingUp()
	created := s.joins(Spec{Origin: OriginBackend, ID: "session-1", CallID: "their-call", ConfigID: "cfg-1", Calls: endsCalls()})

	s.hangsUp(created)

	s.Empty(endedCalls(server), "a call the caller named was ended for everybody on it")
	s.True(s.edges[0].gone(), "the agent is still in the call")
}

func (s *SessionSuite) TestACallerWhoNamesTheSessionsOwnCallKeepsItRunning() {
	// The caller chose the call, so others they invited may be on it.
	server := s.hangingUp()
	created := s.joins(Spec{Origin: OriginBackend, ID: "session-1", CallID: "session-1", CallType: "agent", ConfigID: "cfg-1", Calls: endsCalls()})

	s.hangsUp(created)

	s.Empty(endedCalls(server), "a call the caller named was ended for everybody on it")
}

func (s *SessionSuite) TestHangingUpLetsTheGoodbyeFinish() {
	s.hangingUp()
	created := s.joinsOwnCall(Spec{Origin: OriginBackend, ConfigID: "cfg-1", Calls: endsCalls()})
	events, detach := created.Watch()
	defer detach()

	s.hangsUp(created)

	var turns []agent.Turn
	for event := range events {
		switch event := event.(type) {
		case agent.Interrupted:
			s.Fail("the goodbye was interrupted", "%+v", event)
		case agent.Turn:
			turns = append(turns, event)
		}
	}
	s.Require().NotEmpty(turns, "the goodbye turn never ended")
	for _, turn := range turns {
		s.False(turn.Interrupted, "the goodbye turn was cut short")
	}
}

func (s *SessionSuite) TestEndCallIsNotOfferedInWriting() {
	s.manages()
	created := s.writes(Spec{Origin: OriginBackend, ConfigID: "cfg-1", Calls: endsCalls()})

	s.NotContains(offered(created), "end_call")

	s.Require().NoError(created.StartVoice(s.ctx, Call{}))
	s.Contains(offered(created), "end_call", "starting voice did not offer it")
}

func (s *SessionSuite) TestEndCallIsNotOfferedWithoutAConfig() {
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend, Calls: endsCalls()})

	s.NotContains(offered(created), "end_call")
}

func (s *SessionSuite) TestEndCallIsNotOfferedWhenTheConfigLeavesItOff() {
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend, ConfigID: "cfg-1"})

	s.NotContains(offered(created), "end_call")
}

func (s *SessionSuite) TestTheFirstEndReasonWins() {
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend})
	created.noteEnd(EndTransferred)

	created.SetTimeout(0, TimeoutHangup)

	s.timedOut(created)
	s.Equal(EndTransferred, created.EndReason())
}

func (s *SessionSuite) TestATimeoutKeepsItsReason() {
	s.manages()
	created := s.joins(Spec{Origin: OriginBackend})

	created.SetTimeout(0, TimeoutHangup)

	s.timedOut(created)
	s.Equal(TimeoutHangup, created.EndReason())
}

// A tool the device declared at open is still its own after it is withdrawn: what it
// returned is still in the conversation.
func TestADevicesToolStaysItsOwnAfterItIsWithdrawn(t *testing.T) {
	session := &Session{spec: Spec{Origin: OriginBackend, Tools: []harness.Tool{{Name: "find_department"}}}}

	session.labelMu.Lock()
	session.declare(nil)
	session.labelMu.Unlock()

	if !session.devicesTool("find_department") {
		t.Fatal("a withdrawn tool of the device's counts as a router tool")
	}
	if session.devicesTool("lookup") {
		t.Fatal("a tool the device never declared counts as the device's")
	}
}

// A result handed back from an earlier session of a device's conversation may be of a tool the
// device declared there and not here, so it is the device's once the switch is on (CHA-7328).
func TestAResultHandedBackToADevicesSessionIsTheDevices(t *testing.T) {
	session := &Session{}
	device := Spec{Origin: OriginOf(routing.Caller{UserID: "alice"}.ServerSide, auth.KindAuthenticated), CustomerID: "cha7328-on", Caller: routing.Caller{UserID: "alice"}, CallerKind: auth.KindAuthenticated}
	t.Cleanup(deviceToolsSwitch.EnableForApp(device.CustomerID))
	callers := session.callersTool(device)

	if !callers("lookup", true) {
		t.Fatal("a result handed back counts as a router tool's")
	}
	if callers("lookup", false) {
		t.Fatal("a result of a router tool run in this session counts as the device's")
	}
}

// Off, a result handed back is a source as before; a backend's session has no device at all.
func TestWithTheSwitchOffOrForABackendAResultHandedBackIsNoDevices(t *testing.T) {
	session := &Session{}
	device := Spec{Origin: OriginOf(routing.Caller{UserID: "alice"}.ServerSide, auth.KindAuthenticated), CustomerID: "cha7328-off", Caller: routing.Caller{UserID: "alice"}, CallerKind: auth.KindAuthenticated}
	if session.callersTool(device)("lookup", true) {
		t.Fatal("with the switch off, a result handed back counts as the device's")
	}
	backend := Spec{Origin: OriginOf(routing.Caller{UserID: "alice", ServerSide: true}.ServerSide, auth.KindServer), CustomerID: "cha7328-backend", Caller: routing.Caller{UserID: "alice", ServerSide: true}, CallerKind: auth.KindServer}
	t.Cleanup(deviceToolsSwitch.EnableForApp(backend.CustomerID))
	if session.callersTool(backend) != nil {
		t.Fatal("a backend's session has a device")
	}
}

func (s *CallToolsSuite) TestAConfigWithTheKeypadOnGivesTheAgentItsSettings() {
	spec := FromConfig(store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{
		Keypad: &store.KeypadSettings{Enabled: true, EndKey: "*", WaitMs: 1500}}})

	s.Equal(&agent.KeypadOptions{EndKey: "*", Wait: 1500 * time.Millisecond}, spec.keypad())
}

func (s *CallToolsSuite) TestTheKeypadIsOffByDefault() {
	s.Nil(FromConfig(store.AgentConfig{ID: "cfg-1"}).keypad())
}

func (s *CallToolsSuite) TestATurnedOffKeypadIsOff() {
	spec := FromConfig(store.AgentConfig{ID: "cfg-1", Calls: store.AgentCalls{
		Keypad: &store.KeypadSettings{Enabled: false, EndKey: "#", WaitMs: 2000}}})

	s.Nil(spec.keypad())
}
