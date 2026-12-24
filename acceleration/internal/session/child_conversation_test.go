//go:build integration

package session

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/connectors/core"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/metered"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/permission"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/search"
	"github.com/GetStream/Vision-Agents/acceleration/internal/searchrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// askKid is the tool the parent reaches its child by.
const askKid = "ask_kid"

// childProbeLLM answers every request, and on the parent's first one calls the child. For each
// request it keeps the tools offered, and the spec of the child's session when the request is the
// child's, read from the manager while the child runs.
type childProbeLLM struct {
	mu       sync.Mutex
	manager  *Manager
	childID  string
	asked    []probed
	askedKid bool
}

// probed is one request the model was asked, by the session of the config it ran for.
type probed struct {
	tools []string
	child *Spec
}

func (p *childProbeLLM) Start(context.Context) error { return nil }

func (p *childProbeLLM) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	var tools []string
	for _, tool := range params.Tools {
		tools = append(tools, tool.Name)
	}
	request := probed{tools: tools}
	p.manager.mu.Lock()
	for _, held := range p.manager.sessions {
		if held.spec.ConfigID == p.childID {
			spec := held.spec
			request.child = &spec
		}
	}
	p.manager.mu.Unlock()

	p.mu.Lock()
	p.asked = append(p.asked, request)
	calls := request.child == nil && !p.askedKid && slices.Contains(tools, askKid)
	p.askedKid = p.askedKid || calls
	p.mu.Unlock()

	script := llmtest.New(llm.StreamOptions{ResponseID: params.ID, Provider: p.Provider(), Model: p.Model()})
	script.OutputText("Done.")
	if calls {
		script.ToolCalls(llm.ToolCall{ID: uuid.NewString(), Name: askKid, Arguments: `{"input":"look into it"}`})
	}
	script.Done()
	return script.Stream(), nil
}

func (p *childProbeLLM) Provider() string               { return "stub" }
func (p *childProbeLLM) Model() string                  { return "stub-llm" }
func (p *childProbeLLM) Capabilities() llm.Capabilities { return llm.Capabilities{} }
func (p *childProbeLLM) Close() error                   { return nil }

// child is what the model was asked as the child agent's session: the last such request.
func (p *childProbeLLM) child() (probed, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, request := range slices.Backward(p.asked) {
		if request.child != nil {
			return request, true
		}
	}
	return probed{}, false
}

// ChildConversationSuite is what a child agent a session hands work to keeps of the
// conversation it was handed from: who it answers for, and whether the conversation is one
// person's or everyone's in a thread.
type ChildConversationSuite struct {
	connectorFixture
	model *childProbeLLM
	child store.AgentConfig
}

func TestChildConversationSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ChildConversationSuite))
}

func (s *ChildConversationSuite) SetupTest() {
	s.connectorFixture.SetupTest()
	s.model = &childProbeLLM{}
	s.useManager(config.PermissionsEnforce, slog.New(slog.DiscardHandler))

	// The child is a text agent that binds the connector as the caller's own.
	s.useChild(s.chosen("crm", "whoami"))
}

// useManager runs the test's sessions on a manager whose permissions are in mode, logging to logger.
func (s *ChildConversationSuite) useManager(mode config.PermissionsMode, logger *slog.Logger) {
	transports, err := core.NewTransports(core.TransportsConfig{Resolver: s.resolver, Timeout: fixtureRequestTimeout,
		NewClient: func(timeout time.Duration, wrap func(http.RoundTripper) http.RoundTripper) *http.Client {
			return &http.Client{Transport: wrap(s.provider.Client().Transport), Timeout: timeout}
		}})
	s.Require().NoError(err)
	reasoning := llmrouter.NewRegistry()
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) { return s.model, nil })
	reasoner, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: reasoning, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	// search-fast is the search every session gets when its config names none.
	searching := searchrouter.NewRegistry()
	searching.Register("stub", func(routing.Spec) (search.Provider, error) { return stubSearch{}, nil })
	routes := stubConfig()
	routes.Aliases[defaultSearchTarget] = routing.Alias{Languages: []string{"en"}}
	finder, err := searchrouter.New(searchrouter.Options{Config: routes, Registry: searching, Logger: logger})
	s.Require().NoError(err)
	conversations := persistent.NewForChat(chattest.Client(s.T()))
	s.T().Cleanup(conversations.Close)
	manager, err := NewManager(ManagerOptions{
		LLM: reasoner, Search: finder, Conversations: conversations, Store: s.store, Logger: logger, Permissions: permission.NewChecker(config.Permissions{Mode: mode}, logger),
		Connectors: Connectors{Registry: s.registry, Transports: transports},
		Sandboxes:  metered.NewSandboxes(metered.SandboxesOptions{Logger: logger}),
		Edge: func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return newQuietEdge(), nil
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.Require().NoError(manager.Shutdown()) })
	s.manager, s.model.manager = manager, manager
}

// useChild makes the child a text agent of its own with bindings.
func (s *ChildConversationSuite) useChild(bindings ...store.ConnectorBinding) {
	s.child = store.AgentConfig{CustomerID: s.customerID, Name: "kid-" + uuid.NewString(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, Connectors: bindings}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &s.child))
	s.model.childID = s.child.ID
}

// handsOff opens a text session of the child's parent for alice, changed by shape, has it hand
// work to the child, and returns what the child's model was asked once the parent has the answer.
func (s *ChildConversationSuite) handsOff(shape func(*Spec)) probed {
	spec := Spec{Origin: OriginOf(routing.Caller{UserID: "alice"}.ServerSide, auth.KindAuthenticated),

		CustomerID: s.customerID, Text: true, LLMTarget: "en-low-latency",
		Caller: routing.Caller{UserID: "alice"}, CallerKind: auth.KindAuthenticated,
		Agents: []store.ChildAgent{{Config: s.child.Name, Tool: askKid}},
	}
	shape(&spec)
	parent, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = parent.Close() })

	if spec.PersistConversation {
		// A personal conversation takes its questions by command.
		_, _, err = parent.RespondCommand(s.ctx, uuid.NewString(), "Ask the kid.", "", nil, options.LLM{})
	} else {
		_, err = parent.Respond(s.ctx, "Ask the kid.", nil, options.LLM{})
	}
	s.Require().NoError(err)
	// The parent asks again once the child answered, with its answer.
	s.Require().Eventually(func() bool {
		s.model.mu.Lock()
		defer s.model.mu.Unlock()
		replies := 0
		for _, request := range s.model.asked {
			if request.child == nil && slices.Contains(request.tools, askKid) {
				replies++
			}
		}
		return replies >= 2
	}, 10*time.Second, 10*time.Millisecond, "the parent never read the child's answer")
	asked, ok := s.model.child()
	s.Require().True(ok, "the child was never asked anything")
	return asked
}

// TestAChildsSessionOpensOnTheConnectionItsDelegationWeighed: the parent binds a sensitive
// connector, so the delegation weighs the child's crm on alice's only connected connection. The
// child's session is handed that connection to open crm on.
func (s *ChildConversationSuite) TestAChildsSessionOpensOnTheConnectionItsDelegationWeighed() {
	mine := s.quietConnection()
	parent := s.config(vaultBinding())

	asked := s.handsOff(func(spec *Spec) { spec.ConfigID, spec.ConnectorBindings = parent.ID, parent.Connectors })

	s.Equal(map[string]string{"crm": mine}, asked.child.weighed)
	s.Contains(asked.tools, "crm__whoami")
}

// TestAChildsSessionWithNothingSensitiveImpliesItsConnection: with nothing sensitive the check
// weighs no connection, and the child's session implies crm's connection as before.
func (s *ChildConversationSuite) TestAChildsSessionWithNothingSensitiveImpliesItsConnection() {
	s.quietConnection()
	parent := s.config()

	asked := s.handsOff(func(spec *Spec) { spec.ConfigID = parent.ID })

	s.Empty(asked.child.weighed)
	s.Contains(asked.tools, "crm__whoami")
}

// quietConnection makes crm's latest revision one that sends nothing out, beside vaultConnector,
// and returns alice's only connected crm connection, on that revision.
func (s *ChildConversationSuite) quietConnection() string {
	for _, yaml := range []string{s.quietCRM(s.connectorID, 2), s.vaultManifest()} {
		s.revise(yaml)
	}
	s.revision = 2
	return s.connection("alice", "primary")
}

// A child's run is incognito, which a guest may not ask for. The run is not refused: the router made it incognito, and
// no device asked for it.
func (s *ChildConversationSuite) TestAGuestsChildIsIncognitoAndNotRefused() {
	s.useChild()

	asked := s.handsOff(asGuest)

	s.Equal(auth.KindGuest, asked.child.CallerKind)
	s.True(asked.child.Incognito)
}

// A guest has no session.connectors, so its own session goes without the connectors of its config. The child's session
// goes without them too, or the guest could use the app's connection through the child.
func (s *ChildConversationSuite) TestAGuestsChildGoesWithoutTheConnectorItsConfigBinds() {
	s.useAppBoundChild()

	asked := s.handsOff(asGuest)

	s.NotContains(asked.tools, "crm__whoami", "the guest's child was offered the app's connector")
	s.Empty(asked.child.ConnectorBindings)
}

// Whichever kind of device the parent belongs to, the child's connector, scheduling, search, video, camera and sandbox
// go, as they would from the device's own session.
func (s *ChildConversationSuite) TestAnEndUsersChildLosesEveryFeatureItsConfigTurnedOn() {
	parents := map[string]func(*Spec){
		"guest": asGuest,
		"anonymous device": func(spec *Spec) {
			spec.Caller, spec.CallerKind = routing.Caller{UserID: "anon-1"}, auth.KindAnonymous
			spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
			keepsChildren(spec)
		},
		"the router's session for a Chat guest": func(spec *Spec) {
			spec.Caller, spec.CallerKind, spec.Origin = routing.Caller{}, "", OriginRouter
			spec.ForPerson(auth.KindGuest)
			keepsChildren(spec)
		},
		"minted guest": func(spec *Spec) {
			spec.Caller, spec.CallerKind = routing.Caller{UserID: "guest-1", Guest: true}, auth.KindAuthenticated
			spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
			keepsChildren(spec)
		},
	}
	for name, shape := range parents {
		s.Run(name, func() {
			s.child = store.AgentConfig{CustomerID: s.customerID, Name: "kid-" + uuid.NewString(), Mode: store.AgentModeText,
				Models:     store.AgentModels{LLM: "en-low-latency"},
				Connectors: []store.ConnectorBinding{s.fixed("crm", s.connection("", "primary"), "whoami")},
				Scheduling: store.AgentScheduling{Enabled: true},
				Video:      store.AgentVideo{Source: "camera"},
				Skills:     []string{"vision"},
				Sandbox:    store.AgentSandbox{Provider: daytonaProvider},
			}
			s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &s.child))
			s.model.childID = s.child.ID
			// The rows share one model; a row must not read the last one's child.
			s.model.mu.Lock()
			s.model.asked, s.model.askedKid = nil, false
			s.model.mu.Unlock()

			asked := s.handsOff(shape)

			s.NotContains(asked.tools, "crm__whoami")
			s.Empty(asked.child.ConnectorBindings, "connectors")
			s.False(asked.child.Scheduling.Enabled, "scheduling")
			s.Equal(NoSearch, asked.child.SearchTarget, "search")
			s.Empty(asked.child.VideoSource, "video")
			s.True(asked.child.dropped(permission.SessionVideo), "the vision skill's camera")
			s.Empty(asked.child.Sandbox, "sandbox")
		})
	}
}

// A guest has no agent.delegate, so its session goes without the child agents of its config. A child would otherwise run
// work for the guest that the guest may not ask for itself.
func (s *ChildConversationSuite) TestAGuestsOwnSessionOffersNoChildAgent() {
	s.useAppBoundChild()
	spec := Spec{Origin: OriginOf(routing.Caller{UserID: "guest-1"}.ServerSide, auth.KindGuest),

		CustomerID: s.customerID, Text: true, LLMTarget: "en-low-latency",
		Caller: routing.Caller{UserID: "guest-1"}, CallerKind: auth.KindGuest,
		Agents: []store.ChildAgent{{Config: s.child.Name, Tool: askKid}},
	}
	parent, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = parent.Close() })

	_, err = parent.Respond(s.ctx, "Ask the kid.", nil, options.LLM{})
	s.Require().NoError(err)

	s.Require().Eventually(func() bool {
		s.model.mu.Lock()
		defer s.model.mu.Unlock()
		return len(s.model.asked) > 0
	}, 10*time.Second, 10*time.Millisecond, "the parent's model was never asked")
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.NotContains(s.model.asked[0].tools, askKid)
}

// A guest's session goes without the config's sandbox, but a script skill still loads. If the skill refused the
// session, the guest could open no session of the config.
func (s *ChildConversationSuite) TestAGuestsSessionLoadsAScriptSkillWithoutTheSandbox() {
	config := store.AgentConfig{CustomerID: s.customerID, Name: "forms-" + uuid.NewString(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, Skills: []string{"pdf"},
		Sandbox: store.AgentSandbox{Provider: daytonaProvider}}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &config))
	s.Require().NoError(s.store.Skills.Insert(s.ctx, &store.Skill{CustomerID: s.customerID, ConfigID: config.ID, Name: "pdf",
		Description: "fills in PDF forms", Instructions: "Run the script.", Files: map[string]string{"scripts/fill.py": "print(1)"}}))
	spec := FromConfig(config)
	spec.Origin = OriginBackend
	spec.Text, spec.Caller, spec.CallerKind = true, routing.Caller{UserID: "guest-1"}, auth.KindGuest
	spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)

	opened, err := s.manager.Create(s.ctx, spec)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })

	s.Empty(opened.Spec().Sandbox)
	_, offered := opened.skills.Lookup("pdf")
	s.True(offered)
}

// This is the control for the guest above: the backend and a signed-in user keep the rule that a skill which runs
// scripts needs a sandbox.
func (s *ChildConversationSuite) TestASessionNobodyTookTheSandboxFromRefusesAScriptSkillWithoutOne() {
	config := store.AgentConfig{CustomerID: s.customerID, Name: "forms-" + uuid.NewString(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, Skills: []string{"pdf"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &config))
	s.Require().NoError(s.store.Skills.Insert(s.ctx, &store.Skill{CustomerID: s.customerID, ConfigID: config.ID, Name: "pdf",
		Description: "fills in PDF forms", Instructions: "Run the script.", Files: map[string]string{"scripts/fill.py": "print(1)"}}))
	for _, kind := range []auth.Kind{auth.KindServer, auth.KindAuthenticated} {
		spec := FromConfig(config)
		spec.Origin = OriginBackend
		spec.Text, spec.Caller, spec.CallerKind = true, routing.Caller{UserID: "u-1", ServerSide: kind == auth.KindServer}, kind
		spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)

		opened, err := s.manager.Create(s.ctx, spec)
		if err == nil {
			_ = opened.Close()
		}

		s.ErrorContains(err, `set sandbox to "daytona" in the agent config`, kind)
	}
}

// The backend edits a skill to capture video after the check of a guest's session and before the load. The session must
// load the skill version the check read, or the guest would get the camera. The next check reads the skill again, so a
// backend's carry-on sees the edit.
func (s *ChildConversationSuite) TestASessionLoadsTheSkillsItsOwnCheckRead() {
	config := store.AgentConfig{CustomerID: s.customerID, Name: "watch-" + uuid.NewString(), Mode: store.AgentModeText,
		Models: store.AgentModels{LLM: "en-low-latency"}, Skills: []string{"watcher"}}
	s.Require().NoError(s.store.AgentConfigs.Insert(s.ctx, &config))
	skill := store.Skill{CustomerID: s.customerID, ConfigID: config.ID, Name: "watcher",
		Description: "watches the room", Instructions: "Look."}
	s.Require().NoError(s.store.Skills.Insert(s.ctx, &skill))
	spec := FromConfig(config)
	spec.Origin = OriginBackend
	spec.Text, spec.Caller, spec.CallerKind = true, routing.Caller{UserID: "guest-1"}, auth.KindGuest
	spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	s.Require().NoError(s.manager.checkPermissions(s.ctx, &spec))

	skill.CaptureVideo = true
	s.Require().NoError(s.store.Skills.Update(s.ctx, &skill))

	s.False(s.capturesOnLoad(spec), "the guest's session loaded the edited skill")
	spec.CarriedOn(routing.Caller{UserID: "u", ServerSide: true}, auth.KindServer)
	s.Require().NoError(s.manager.checkPermissions(s.ctx, &spec))
	s.True(s.capturesOnLoad(spec), "the backend's carry-on loaded the skills the guest's check read")
}

// capturesOnLoad reports whether a skill the session loads turns the camera on.
func (s *ChildConversationSuite) capturesOnLoad(spec Spec) bool {
	skills, err := s.manager.skills(s.ctx, spec)
	s.Require().NoError(err)
	return slices.ContainsFunc(skills.Skills, func(skill harness.Skill) bool { return skill.CaptureVideo })
}

// This is the control: a signed-in user has every permission, so a check that dropped the child's connector for every
// device would fail it.
func (s *ChildConversationSuite) TestASignedInUsersChildKeepsTheConnectorItsConfigBinds() {
	s.useAppBoundChild()

	asked := s.handsOff(func(*Spec) {})

	s.Contains(asked.tools, "crm__whoami")
}

// This is the control for the backend: it opens a session for a guest as a server-side caller, which is not checked.
func (s *ChildConversationSuite) TestAChildOfTheBackendsSessionForAGuestKeepsItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		spec.Caller, spec.CallerKind = routing.Caller{UserID: "guest-1", ServerSide: true}, auth.KindServer
		spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	})

	s.Contains(asked.tools, "crm__whoami")
}

// This is the control for a session the router opens on its own, such as one for a chat message: it names no caller
// kind, so it is not checked.
func (s *ChildConversationSuite) TestAChildOfASessionTheRouterOpensKeepsItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		spec.Caller, spec.CallerKind = routing.Caller{}, ""
		spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	})

	s.Contains(asked.tools, "crm__whoami")
}

// reopens makes spec the reopening of a conversation that ended, a session the backend opened.
func (s *ChildConversationSuite) reopens(spec *Spec) {
	first, err := s.manager.Create(s.ctx, Spec{Origin: OriginOf(routing.Caller{UserID: "guest-1", ServerSide: true}.ServerSide, auth.KindServer), CustomerID: s.customerID, Text: true, PersistConversation: true,
		LLMTarget: "en-low-latency", Caller: routing.Caller{UserID: "guest-1", ServerSide: true}, CallerKind: auth.KindServer})
	s.Require().NoError(err)
	s.Require().NoError(first.Close())
	spec.ID, spec.ConversationID, spec.Reopened = first.ID(), first.Spec().ConversationID, first.CreatedAt()
	spec.PersistConversation, spec.BackendOpened = true, true
}

// A guest carries on a session the backend opened, so its own session keeps what the session had. The child is a new
// session with no such history, and gets the guest's check in full.
func (s *ChildConversationSuite) TestAChildOfAGuestsCarryOnOfABackendsSessionLosesItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		asGuest(spec)
		s.reopens(spec)
		spec.inheritedPermissions = []permission.Name{
			permission.SessionConnectors, permission.SearchRun, permission.TaskManage, permission.AgentDelegate,
		}
	})

	s.NotContains(asked.tools, "crm__whoami", "the child was offered a connector the guest may not use")
	s.Empty(asked.child.ConnectorBindings)
}

// A delivery reopens the conversation through a carry-on for the guest's task. The guest can send turns into it, so its
// child is checked as the guest's would be.
func (s *ChildConversationSuite) TestAChildOfAScheduledDeliveryThatReopensAGuestsConversationLosesItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		s.reopens(spec)
		spec.CarriedOn(routing.Caller{UserID: "guest-1", ServerSide: true, Guest: true}, auth.KindGuest)
	})

	s.NotContains(asked.tools, "crm__whoami", "the child was offered a connector the guest may not use")
}

// The router opens a run for the guest's task as a server-side caller of the guest's kind. The child copies that caller
// and gets the guest's check.
func (s *ChildConversationSuite) TestAChildOfAGuestsScheduledRunLosesItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		asGuestsRun(spec)
		keepsChildren(spec)
	})

	s.NotContains(asked.tools, "crm__whoami", "the child was offered a connector the guest may not use")
	s.Empty(asked.child.ConnectorBindings)
}

// A run that places a call navigates what answers. The run needs that to deliver the task, so a guest's lack of it is
// not a refusal.
func (s *ChildConversationSuite) TestAGuestsScheduledRunIsNotRefusedWhatItAsksFor() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		asGuestsRun(spec)
		keepsChildren(spec)
		spec.Navigating = true
	})

	s.NotContains(asked.tools, "crm__whoami")
}

// A run that places a call navigates. The run is not refused for it, and its session still goes without what a guest may
// not use.
func (s *ChildConversationSuite) TestAGuestsNavigatingRunGoesWithoutTheSchedulingAndSearchOfItsConfig() {
	spec := Spec{Origin: OriginBackend, CustomerID: s.customerID, Text: true, LLMTarget: "en-low-latency", Navigating: true,
		Scheduling: store.AgentScheduling{Enabled: true}}
	asGuestsRun(&spec)

	run, err := s.manager.Create(s.ctx, spec)

	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = run.Close() })
	s.False(run.Spec().Scheduling.Enabled)
	s.Equal(NoSearch, run.Spec().SearchTarget)
}

// A run that carries on a guest's conversation keeps what the guest asked for there. The guest can send turns into the
// run, so the run goes without the memory the guest may not use, and is not refused for it.
func (s *ChildConversationSuite) TestAGuestsScheduledRunGoesWithoutTheMemoryItCarriesOn() {
	spec := Spec{Origin: OriginBackend, CustomerID: s.customerID, Text: true, LLMTarget: "en-low-latency", Memory: MemorySpec{UserID: "guest-1"}}
	asGuestsRun(&spec)

	run, err := s.manager.Create(s.ctx, spec)

	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = run.Close() })
	s.Empty(run.Spec().Memory.UserID)
}

// In shadow the run keeps what its config turned on, and the drop that enforce would make is counted.
func (s *ChildConversationSuite) TestShadowKeepsAGuestsScheduledRunsSchedulingAndCountsIt() {
	s.useManager(config.PermissionsShadow, slog.New(slog.DiscardHandler))
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.TaskManage))
	before := testutil.ToFloat64(counted)
	spec := Spec{Origin: OriginBackend, CustomerID: s.customerID, Text: true, LLMTarget: "en-low-latency", Scheduling: store.AgentScheduling{Enabled: true}}
	asGuestsRun(&spec)

	run, err := s.manager.Create(s.ctx, spec)

	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = run.Close() })
	s.True(run.Spec().Scheduling.Enabled)
	s.GreaterOrEqual(testutil.ToFloat64(counted)-before, 1.0)
}

// This is the control for a run: a signed-in user has every permission, so the run's child keeps what its config binds.
func (s *ChildConversationSuite) TestAChildOfASignedInUsersScheduledRunKeepsItsConnector() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) {
		spec.Caller, spec.CallerKind = routing.Caller{UserID: "alice", ServerSide: true}, auth.KindAuthenticated
		spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	})

	s.Contains(asked.tools, "crm__whoami")
}

// In shadow the child keeps the connector, and the drop that enforce would make is counted and logged for the child's
// session, as for any session of a guest.
func (s *ChildConversationSuite) TestShadowKeepsAGuestsChildsConnectorAndCountsIt() {
	logged := &syncBuffer{}
	s.useManager(config.PermissionsShadow, slog.New(slog.NewTextHandler(logged, nil)))
	s.useAppBoundChild()
	counted := permission.WouldRefuse.WithLabelValues(permission.CheckSessionDrop, string(auth.KindGuest), string(permission.SessionConnectors))
	before := testutil.ToFloat64(counted)

	// The parent turns search off, so its own line does not hold back the child's for a minute.
	asked := s.handsOff(func(spec *Spec) {
		asGuest(spec)
		spec.SearchTarget = NoSearch
	})

	s.Contains(asked.tools, "crm__whoami")
	s.GreaterOrEqual(testutil.ToFloat64(counted)-before, 1.0)
	var drops []string
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if strings.Contains(line, "would take a feature out of a device's session") {
			drops = append(drops, line)
		}
	}
	s.Require().Len(drops, 1)
	s.Contains(drops[0], "session="+asked.child.ID)
	s.Contains(drops[0], string(permission.SessionConnectors))
}

// A backend opens a thread for one of its users (Manager.resolveThreadChannel): Thread with a server-side caller naming
// alice. The child gets none of alice's connection either.
func (s *ChildConversationSuite) TestAChildOfABackendOpenedThreadUsesNoOnesConnection() {
	s.connection("alice", "primary")

	asked := s.handsOff(func(spec *Spec) { spec.Thread, spec.CallerKind = true, auth.KindServer })

	s.NotContains(asked.tools, "crm__whoami", "the child of a backend-opened thread was handed alice's connection")
}

// Sharing takes away a person's connection, not the app's own, so a child bound to the app's connection keeps it in a
// thread.
func (s *ChildConversationSuite) TestAThreadChildKeepsTheAppsOwnConnection() {
	s.useAppBoundChild()

	asked := s.handsOff(func(spec *Spec) { spec.Thread, spec.CallerKind = true, auth.KindServer })

	s.Contains(asked.tools, "crm__whoami", "the child of a thread lost the app's own connection")
}

// Alice has one connected connection that the child's binding would use for her. In a thread, other participants'
// messages reach the parent as if Alice sent them. So the child is offered none of her connection, as the parent is not.
func (s *ChildConversationSuite) TestAChildOfAThreadEveryoneWritesInUsesNoOnesConnection() {
	s.connection("alice", "primary")

	asked := s.handsOff(func(spec *Spec) { spec.Thread = true })

	s.NotContains(asked.tools, "crm__whoami", "the child was handed alice's connection in a thread everyone writes in")
	s.True(asked.child.Shared())
	s.True(asked.child.Thread)
}

// In a conversation open to its members, what the child reads through alice's connection reaches every member.
func (s *ChildConversationSuite) TestAChildOfAMembersSharedConversationUsesNoOnesConnection() {
	s.connection("alice", "primary")

	asked := s.handsOff(func(spec *Spec) { spec.MembersShared = true })

	s.NotContains(asked.tools, "crm__whoami", "the child of a members-shared conversation was handed alice's connection")
	s.True(asked.child.MembersShared)
}

// This is the control: outside a thread the child uses Alice's connection.
func (s *ChildConversationSuite) TestAChildOfOnePersonsConversationKeepsTheirConnection() {
	s.connection("alice", "primary")

	asked := s.handsOff(func(*Spec) {})

	s.Contains(asked.tools, "crm__whoami", "alice's own connection reaches the child of her own conversation")
	s.False(asked.child.Shared())
	s.False(asked.child.Thread)
	s.False(asked.child.Dispatched)
	s.Empty(asked.child.HandedOutBy)
}

// The child keeps Dispatched and HandedOutBy to mark it as part of the same hand-out as its parent. Nothing reads them
// for a child today. The router sets them only on a backend's session with no caller user, so the test sets them on
// Alice's session to see that they carry over.
func (s *ChildConversationSuite) TestAChildOfAHandedOutMessageIsMarkedAsTheSameHandOut() {
	asked := s.handsOff(func(spec *Spec) { spec.Dispatched, spec.HandedOutBy = true, "writer-1" })

	s.True(asked.child.Dispatched)
	s.Equal("writer-1", asked.child.HandedOutBy)
	s.False(asked.child.Thread, "a hand-out is no thread")
}

// useAppBoundChild makes the child bind the connector to the app's own connection, which serves every
// caller, so the child is offered its tool whoever the caller is.
func (s *ChildConversationSuite) useAppBoundChild() {
	s.useChild(s.fixed("crm", s.connection("", "primary"), "whoami"))
}

// asGuest makes the parent's session one that a guest's device opened.
func asGuest(spec *Spec) {
	spec.Caller, spec.CallerKind = routing.Caller{UserID: "guest-1"}, auth.KindGuest
	spec.Origin = OriginOf(spec.Caller.ServerSide, spec.CallerKind)
	keepsChildren(spec)
}

// keepsChildren lets a device's session keep its child agents, as a carry-on of a session the backend
// opened does. A device's own session has none.
func keepsChildren(spec *Spec) {
	spec.inheritedPermissions = append(spec.inheritedPermissions, permission.AgentDelegate)
}
