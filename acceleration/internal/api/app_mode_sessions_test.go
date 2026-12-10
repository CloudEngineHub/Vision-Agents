//go:build integration

package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
)

// AppModeSessionsSuite opens sessions with the suite's apps answering as app mode does,
// where each customer acts in an app of its own and a conversation is kept only somewhere
// safe to keep it.
type AppModeSessionsSuite struct {
	RouterSuite
}

func TestAppModeSessionsSuite(t *testing.T) {
	runSuite(t, new(AppModeSessionsSuite))
}

// counted is the value of the series name with labels in the registry /metrics serves, 0 for
// one not there.
func (s *AppModeSessionsSuite) counted(name string, labels map[string]string) float64 {
	families, err := prometheus.DefaultGatherer.Gather()
	s.Require().NoError(err)
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			got := map[string]string{}
			for _, pair := range metric.GetLabel() {
				got[pair.GetName()] = pair.GetValue()
			}
			if maps.Equal(got, labels) {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// endsOf is how many sessions were counted ended under reason, a customer_config failure
// while starting.
func (s *AppModeSessionsSuite) endsOf(reason string) float64 {
	return s.counted("router_session_ends_total", map[string]string{
		"reason": reason, "failed": "true", "fault": "customer_config", "stage": "starting"})
}

// startupsFailed is how many web voice starts were counted as failed in the create stage.
func (s *AppModeSessionsSuite) startupsFailed() float64 {
	return s.counted("router_agent_startup_failures_total", map[string]string{
		"stage": "create", "kind": "web", "cause": "error"})
}

func (s *AppModeSessionsSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.setApps(s.customerID(), func(apps *suiteApps) { apps.perApp = true })
}

func (s *AppModeSessionsSuite) TestAPersistedTextSessionWithoutAnIdentityIsRefused() {
	// The conversation used to be held and quietly not kept anywhere.
	s.setApps(s.customerID(), func(apps *suiteApps) { apps.nowhere[s.customerID()] = true })

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", textSession(nil))

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "call through the gateway with Stream keys that belong to the app")
}

func (s *AppModeSessionsSuite) TestAPersistedTextSessionIntoAnAppRefusingItsKeysIsNotTheDeploymentsToFix() {
	// The customer's own app refusing its keys is not answered with the deployment's
	// STREAM_API_KEY, which only a self-hosted router in deployment mode is told (AI-3566).
	own := s.giveApp(s.customerID(), 4242, "own-key")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		own.RefuseWith(method, "", chattest.Refusal{Status: http.StatusUnauthorized, Code: 2, Message: "api_key not valid"})
	}

	status, payload := s.serverClient.call(http.MethodPost, "/v1/agents/sessions", textSession(nil))
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))

	s.Equal(http.StatusBadRequest, status, string(payload))
	s.Equal("invalid_request", answered.Error.Code)
	s.Equal("Stream does not accept the Stream keys of the app: "+
		"correct the keys in the gateway, or set incognito to true", answered.Error.Message)
	s.NotContains(answered.Error.Message, "STREAM_API_KEY")
	s.NotContains(string(payload), "api_key not valid", "Stream's own words stay in the log")
}

func (s *AppModeSessionsSuite) TestAnIncognitoSessionNeedsNoStreamApp() {
	s.setApps(s.customerID(), func(apps *suiteApps) { apps.nowhere[s.customerID()] = true })
	incognito := textSession(nil)
	incognito.Incognito = pointerTo(true)

	created := s.serverClient.createSession(incognito)

	s.NotEmpty(created.Id)
}

func (s *AppModeSessionsSuite) TestAPersistedTextSessionIntoAnUnsafeAppIsRefused() {
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{
		ID:           4242,
		ChannelTypes: map[string]map[string][]string{"agent": {"user": {"update-channel-owner"}}},
		CallTypes:    []string{"agent"},
	})
	ended := s.endsOf("create_no_channel_type")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", textSession(nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the grants of the channel type "agent" let clients create, change or join channels, `+
		"or read channels that they are not members of: restrict the grants", failure)
	s.Equal(1.0, s.endsOf("create_no_channel_type")-ended, "the refusal is an end for the customer's setup")
}

func (s *AppModeSessionsSuite) TestAPersistedTextSessionIntoAnAppWithoutTheChannelTypeIsRefused() {
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, CallTypes: []string{"agent"}})
	ended := s.endsOf("create_no_channel_type")

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/agents/sessions", textSession(nil))

	s.Equal(http.StatusBadRequest, status)
	s.Equal(`the Stream app of the app has no channel type "agent"`, failure)
	s.Equal(1.0, s.endsOf("create_no_channel_type")-ended, "the refusal is an end for the customer's setup")
}

func (s *AppModeSessionsSuite) TestAVoiceSessionIntoAnAppWithoutTheCallTypeIsRefused() {
	// Stream used to refuse the call itself, saying only that the call type does not exist.
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, ChannelTypes: map[string]map[string][]string{"agent": {}}})
	ended, started := s.endsOf("create_no_call_type"), s.startupsFailed()

	status, failure := s.errorOf(http.MethodPost, "/v1/agents/sessions", CreateSessionRequest{StartVoice: pointerTo(true)})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNotConfigured, failure.Code)
	s.Equal(1.0, s.endsOf("create_no_call_type")-ended, "the refusal is an end for the customer's setup")
	// Other suites fail voice starts too, so this is a floor.
	s.GreaterOrEqual(s.startupsFailed()-started, 1.0, "the start-up is counted failed in the create stage")
	s.Contains(failure.Message, `getstream api CreateCallType --request '{"name":"agent"}'`)
	// The check fires before anything is written to the customer's app: no orphan channel.
	for _, r := range own.Requests("own-key") {
		s.False(r.Writes(), "a refused voice create must not write to the customer's app (got %s %s)", r.Method, r.Path)
	}
}

func (s *AppModeSessionsSuite) TestStartingVoiceInAnAppWithoutTheCallTypeIsRefused() {
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, ChannelTypes: map[string]map[string][]string{"agent": {}}})
	opened := s.serverClient.createSession(textSession(nil))

	status, failure := s.errorOf(http.MethodPost, "/v1/agents/sessions/"+opened.Id+"/voice", nil)

	s.Equal(http.StatusBadRequest, status)
	s.Equal(codeNotConfigured, failure.Code)
	s.Contains(failure.Message, `getstream api CreateCallType --request '{"name":"agent"}'`)
	s.Empty(s.serverClient.getSession(opened.Id).CallId, "the conversation carries on in writing")
}

func (s *AppModeSessionsSuite) TestAVoiceSessionIntoAnAppWithTheCallTypeJoinsIt() {
	s.giveApp(s.customerID(), 4242, "own-key")

	opened := s.serverClient.createSession(CreateSessionRequest{StartVoice: pointerTo(true)})

	s.Equal(opened.Id, opened.CallId)
}

func (s *AppModeSessionsSuite) TestAVoiceSessionIntoAnAppNobodyCouldAskIsNotRefusedForTheCallType() {
	// Only Stream saying the call type is missing refuses: an app that could not be read is
	// left to the call, as it was before the check.
	closed := httptest.NewServer(nil)
	closed.Close()
	s.setApps(s.customerID(), func(apps *suiteApps) {
		apps.own[s.customerID()] = streamapp.Identity{
			CustomerID: s.customerID(), StreamApp: 4242, APIKey: "own-key",
			Secret: streamapp.NewSecret("own-key-secret"), BaseURL: closed.URL, Registered: true,
		}
	})
	incognito := CreateSessionRequest{StartVoice: pointerTo(true), Incognito: pointerTo(true)}

	opened := s.serverClient.createSession(incognito)

	s.Equal(opened.Id, opened.CallId)
}

func (s *AppModeSessionsSuite) TestAResumedLegacyConversationAsksForAFork() {
	// Begun in the shared app before the customer registered its own; once the fallback
	// is off it is read there and not added to.
	created := s.serverClient.createSession(textSession(nil))
	s.Require().NotNil(created.ConversationId)
	s.Require().Equal(http.StatusNoContent, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+created.Id+"/stop", nil, nil))
	s.giveApp(s.customerID(), 4242, "own-key")
	s.setApps(s.customerID(), func(apps *suiteApps) { apps.readOnly[s.customerID()] = true })

	status, failure := s.serverClient.failure(http.MethodPost,
		"/v1/agents/sessions/"+created.Id+"/respond", SayRequest{Text: "still there?"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "is read-only: fork a session of the conversation to continue it")
}

func (s *AppModeSessionsSuite) TestAVoiceSessionForAnUnregisteredAppNeedsNoAgentCallType() {
	// MC: the callable check is skipped when the identity is not Registered (deployment
	// mode acting in a customer's own app key without a forwarded registration), so the
	// session is not refused even if the app has no agent call type.
	own := chattest.NewServer(s.T())
	own.SetApp(chattest.App{ID: 4242, ChannelTypes: map[string]map[string][]string{"agent": {}}})
	s.setApps(s.customerID(), func(apps *suiteApps) {
		apps.own[s.customerID()] = streamapp.Identity{
			CustomerID: s.customerID(), StreamApp: 4242, APIKey: "own-key",
			Secret: streamapp.NewSecret("own-key-secret"), BaseURL: own.URL,
			Registered: false,
		}
	})
	incognito := CreateSessionRequest{StartVoice: pointerTo(true), Incognito: pointerTo(true)}

	opened := s.serverClient.createSession(incognito)

	s.Equal(opened.Id, opened.CallId)
}

func (s *AppModeSessionsSuite) TestASocketVoiceSessionNeedsNoAgentCallType() {
	// ME: socket sessions carry their own edge (spec.Edge != nil), so callable is skipped
	// even when the customer's Registered app has no agent call type.
	own := s.giveApp(s.customerID(), 4242, "own-key")
	own.SetApp(chattest.App{ID: 4242, ChannelTypes: map[string]map[string][]string{"agent": {}}})

	connection := s.serverClient.opens("/v1/agents/socket")
	s.Require().NoError(connection.WriteJSON(map[string]any{
		"type": "start", "sample_rate": 24_000,
		"session": map[string]any{"incognito": true},
	}))
	answered := s.await(connection, "session")

	s.NotEmpty(answered["session"].(map[string]any)["id"])
}

// errorOf makes a request and returns the failure it was answered with.
func (s *AppModeSessionsSuite) errorOf(method, path string, body any) (int, ErrorDetail) {
	status, payload := s.serverClient.call(method, path, body)
	var answered ErrorResponse
	s.Require().NoError(json.Unmarshal(payload, &answered), string(payload))
	return status, answered.Error
}
