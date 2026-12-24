//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// FailedTurnReasonSuite is a turn whose model provider fails it, on the deployment's account or
// the app's own: what the agent log, the session's error frame and the person writing in a
// thread are told. A turn held
// over the customer's texting line (telnyxLine) is answered in a thread channel, as a Slack
// thread is. A database of its own, as the line's inbound worker claims every row in it.
type FailedTurnReasonSuite struct {
	telnyxLine
	// streams has the model fail once its stream opened, as a provider that says so in the
	// stream does, rather than refuse the request outright.
	streams atomic.Bool
}

func TestFailedTurnReasonSuite(t *testing.T) {
	runSuite(t, new(FailedTurnReasonSuite))
}

func (s *FailedTurnReasonSuite) SetupSuite() {
	s.database = "failed_turn_reason"
	s.llmInstances = []routing.ProviderConfig{
		{Provider: "unfunded", Model: "unfunded-model", Languages: []string{"la"}},
	}
	s.llmFactories = func(registry *llmrouter.Registry) {
		registry.Register("unfunded", func(routing.Spec) (llmrouter.Provider, error) {
			return &unfundedLLM{streams: &s.streams}, nil
		})
	}
	s.telnyxLine.SetupSuite()
}

func (s *FailedTurnReasonSuite) SetupTest() {
	s.telnyxLine.SetupTest()
	s.streams.Store(false)
	s.config.Models.LLM = "unfunded/unfunded-model"
	s.Require().NoError(s.store.AgentConfigs.Update(context.Background(), &s.config))
}

// unfundedKey is the key the unfunded models' failures echo, as a provider that quotes the
// request's headers does: nothing a customer reads may hold it.
const unfundedKey = "sk-test-0123456789abcdefghijklmnop"

// unfundedQuota is what the unfunded models' provider says of the account.
const unfundedQuota = "429 Too Many Requests insufficient_quota: You exceeded your current quota"

// unfundedLLM fails every request on the deployment's own account, as a provider whose account
// is out of quota does, or, with streams set, rate limits it once its stream opened.
type unfundedLLM struct {
	scriptedLLM
	streams *atomic.Bool
}

func (f *unfundedLLM) Provider() string { return "unfunded" }
func (f *unfundedLLM) Model() string    { return "unfunded-model" }

func (f *unfundedLLM) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if !f.streams.Load() {
		return nil, &llm.ProviderFailure{Status: http.StatusTooManyRequests, Code: "insufficient_quota",
			Err: fmt.Errorf("unfunded: %s (Authorization: Bearer %s)", unfundedQuota, unfundedKey)}
	}
	script := llmtest.New(llm.StreamOptions{ResponseID: params.ID, Provider: f.Provider(), Model: f.Model()})
	script.Fail(&llm.ProviderFailure{Transient: true, Code: "rate_limit_exceeded",
		Err: fmt.Errorf("unfunded: rate_limit_exceeded: slow down (Authorization: Bearer %s)", unfundedKey)}, "llm")
	return script.Stream(), nil
}

// The deployment's own account out of quota is none of the caller's business, and not theirs to
// fix: the caller is told only that something went wrong.
func (s *FailedTurnReasonSuite) TestTheDeploymentsAccountOutOfQuotaIsNotToldToTheCaller() {
	_, failed := s.failTurn(s.onConfig())

	s.Equal(errcode.ModelFailed, failed["code"])
	s.Equal(somethingWentWrong, failed["error"])
	s.NotContains(fmt.Sprint(failed), unfundedKey)
}

func (s *FailedTurnReasonSuite) TestTheDeploymentsAccountOutOfQuotaIsNotLogged() {
	session, _ := s.failTurn(s.onConfig())

	runtime := s.loggedRow(session, "runtime_error")
	s.Equal("Agent runtime failed: llm", runtime.Message)
	s.Equal(somethingWentWrong, (*runtime.Details)["error_message"])
	s.NotContains(*runtime.Details, "error_code")
}

// A rate limit is told on any account: it passes, and asking again is the caller's to do.
func (s *FailedTurnReasonSuite) TestAStreamRateLimitedIsToldToTheCaller() {
	s.streams.Store(true)
	_, failed := s.failTurn(s.onConfig())

	s.Equal(llm.FailureReasonText(llm.ReasonRateLimited), failed["error"])
	s.NotContains(fmt.Sprint(failed), unfundedKey)
}

func (s *FailedTurnReasonSuite) TestTheAppsOwnModelOutOfQuotaIsToldToTheCaller() {
	_, failed := s.failTurn(s.onOwnModel())

	s.Equal(errcode.ModelFailed, failed["code"])
	s.Equal(llm.FailureReasonText(llm.ReasonQuota), failed["error"])
	s.NotContains(fmt.Sprint(failed), "insufficient_quota", "the provider's own words stay in the log")
	s.NotContains(fmt.Sprint(failed), unfundedKey)
}

func (s *FailedTurnReasonSuite) TestTheAppsOwnModelOutOfQuotaIsLoggedWithTheProvidersWords() {
	session, _ := s.failTurn(s.onOwnModel())

	runtime := s.loggedRow(session, "runtime_error")
	s.Contains(runtime.Message, llm.FailureReasonText(llm.ReasonQuota))
	s.Equal(llm.ReasonQuota, (*runtime.Details)["error_code"])
	s.Contains((*runtime.Details)["error_message"], unfundedQuota)
	s.NotContains(fmt.Sprint(*runtime.Details), unfundedKey, "the row keeps the key the provider echoed")
	s.NotContains(runtime.Message, unfundedKey)
}

func (s *FailedTurnReasonSuite) TestAThreadWhoseTurnFailedIsToldToTryAgain() {
	s.threadToldToTryAgain()
}

func (s *FailedTurnReasonSuite) TestAThreadWhoseStreamFailedIsToldToTryAgain() {
	s.streams.Store(true)
	s.threadToldToTryAgain()
}

// onConfig is a session on the suite's agent config, whose model runs on the deployment's key.
func (s *FailedTurnReasonSuite) onConfig() CreateSessionRequest {
	return CreateSessionRequest{ConfigId: &s.config.ID}
}

// onOwnModel is a session on a model of the app's own, served on the app's own key, whose
// account is out of quota.
func (s *FailedTurnReasonSuite) onOwnModel() CreateSessionRequest {
	name := "own-" + s.utils.uuid()
	s.Require().Equal(http.StatusCreated, s.serverClient.do(http.MethodPost, "/v1/agents/models", map[string]any{
		"name": name, "base_url": "https://8.8.8.8/v1", "model": "acme/unfunded", "api_key": unfundedKey,
	}, nil))
	request := textSession(nil)
	request.Llm = pointerTo("custom/" + name)
	return request
}

// failTurn asks a session one question, which the model fails, and returns the session's id
// and the error frame its watcher got.
func (s *FailedTurnReasonSuite) failTurn(request CreateSessionRequest) (string, map[string]any) {
	opened := s.serverClient.createSession(request)
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{Text: "Is invoice 7 paid?"}, nil))
	return opened.Id, s.await(watching, "error")
}

// loggedRow waits for the session's log row of kind, and returns it with its details.
func (s *FailedTurnReasonSuite) loggedRow(session, kind string) AgentLog {
	var found AgentLog
	s.Require().Eventually(func() bool {
		var page AgentLogPage
		if s.serverClient.do(http.MethodGet, "/v1/agents/logs?limit=50&session_id="+session, nil, &page) != http.StatusOK {
			return false
		}
		for _, item := range page.Items {
			if item.EventType == kind {
				return s.serverClient.do(http.MethodGet, "/v1/agents/logs/"+item.Id, nil, &found) == http.StatusOK
			}
		}
		return false
	}, settleFor, 20*time.Millisecond, "no %s row was logged", kind)
	s.Require().NotNil(found.Details)
	return found
}

// threadToldToTryAgain texts the line twice, each turn failing, and checks each is answered with
// the notice once.
func (s *FailedTurnReasonSuite) threadToldToTryAgain() {
	person := s.utils.number()
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.line, person, "Is invoice 7 paid?"), time.Now()))
	channel := s.threadChannel(person)
	s.Equal(telnyxMessage{from: s.line, to: person, text: conversation.FailedTurnNotice}, s.took(1)[0].withoutAuthorization())
	s.threadTurnIsFree(channel)

	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.line, person, "Hello?"), time.Now()))
	s.Equal(telnyxMessage{from: s.line, to: person, text: conversation.FailedTurnNotice}, s.took(2)[1].withoutAuthorization(),
		"a second failed turn is told too")
	s.threadTurnIsFree(channel)
	s.Never(func() bool { return len(s.telnyx().sent()) > 2 }, dropped, 20*time.Millisecond, "a notice was sent twice")
}
