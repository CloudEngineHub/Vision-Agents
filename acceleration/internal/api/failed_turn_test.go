//go:build integration

package api

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// FailedTurnSuite is a conversation whose model fails one turn, as a provider out of credit
// does, and answers the next: one held through the sessions API, and one held over a
// customer's texting line (telnyxLine), whose thread channel is answered as a Slack thread's
// is. A database of its own, as the line's inbound worker claims every row in it.
type FailedTurnSuite struct {
	telnyxLine
	// down has the faltering model fail every request while it is set.
	down atomic.Bool
	// streams has a request the faltering model fails fail once its stream opened, as a
	// provider that says so in the stream does, rather than be refused outright.
	streams atomic.Bool
}

func TestFailedTurnSuite(t *testing.T) {
	runSuite(t, new(FailedTurnSuite))
}

func (s *FailedTurnSuite) SetupSuite() {
	s.database = "failed_turn"
	s.llmInstances = []routing.ProviderConfig{
		{Provider: "faltering", Model: "faltering-model", Languages: []string{"la"}},
	}
	s.llmFactories = func(registry *llmrouter.Registry) {
		registry.Register("faltering", func(routing.Spec) (llmrouter.Provider, error) {
			return &falteringLLM{scriptedLLM: scriptedLLM{recites: true}, down: &s.down, streams: &s.streams}, nil
		})
	}
	s.telnyxLine.SetupSuite()
}

func (s *FailedTurnSuite) SetupTest() {
	s.telnyxLine.SetupTest()
	s.down.Store(false)
	s.streams.Store(false)
	s.config.Models.LLM = "faltering/faltering-model"
	s.Require().NoError(s.store.AgentConfigs.Update(s.T().Context(), &s.config))
}

// falteringLLM fails every request while down is set, and otherwise recites what it was
// handed, one message a line.
type falteringLLM struct {
	scriptedLLM
	down, streams *atomic.Bool
}

func (f *falteringLLM) Provider() string { return "faltering" }
func (f *falteringLLM) Model() string    { return "faltering-model" }

// outOfCredit is the faltering model's failure.
const outOfCredit = "faltering: the account is out of credit"

func (f *falteringLLM) Create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if !f.down.Load() {
		return f.scriptedLLM.Create(ctx, params)
	}
	if !f.streams.Load() {
		return nil, errors.New(outOfCredit)
	}
	script := llmtest.New(llm.StreamOptions{ResponseID: params.ID, Provider: f.Provider(), Model: f.Model()})
	script.Fail(errors.New(outOfCredit), "llm")
	return script.Stream(), nil
}

func (s *FailedTurnSuite) TestASessionWhoseRequestWasRefusedAnswersItsNextMessage() {
	s.sessionFailsThenAnswers()
}

func (s *FailedTurnSuite) TestASessionWhoseStreamFailedAnswersItsNextMessage() {
	s.streams.Store(true)
	s.sessionFailsThenAnswers()
}

func (s *FailedTurnSuite) TestAThreadWhoseRequestWasRefusedAnswersItsNextMessage() {
	s.threadFailsThenAnswers()
}

func (s *FailedTurnSuite) TestAThreadWhoseStreamFailedAnswersItsNextMessage() {
	s.streams.Store(true)
	s.threadFailsThenAnswers()
}

// sessionFailsThenAnswers asks a session one question the model fails, stops it, and asks the
// conversation another once the model is back.
func (s *FailedTurnSuite) sessionFailsThenAnswers() {
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &s.config.ID})
	s.down.Store(true)
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{Text: "Is invoice 7 paid?"}, nil))
	s.await(watching, "error")
	s.serverClient.stopSession(opened.Id)

	s.down.Store(false)
	watching = s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{Text: "When?"}, nil))
	recited, _ := s.await(watching, "responded")["text"].(string)

	s.handedOnlyUserMessages(recited)
}

// A session left open across the failed turn answers from what the agent kept in memory, not
// from what Chat holds.
func (s *FailedTurnSuite) TestASessionLeftOpenAcrossAFailedRequestAnswersItsNextMessage() {
	s.openSessionFailsThenAnswers()
}

func (s *FailedTurnSuite) TestASessionLeftOpenAcrossAFailedStreamAnswersItsNextMessage() {
	s.streams.Store(true)
	s.openSessionFailsThenAnswers()
}

func (s *FailedTurnSuite) openSessionFailsThenAnswers() {
	opened := s.serverClient.createSession(CreateSessionRequest{ConfigId: &s.config.ID})
	s.down.Store(true)
	watching := s.serverClient.opens("/v1/agents/sessions/" + opened.Id + "/events")
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{Text: "Is invoice 7 paid?"}, nil))
	s.await(watching, "error")
	s.Empty(s.await(watching, "responded")["text"])

	s.down.Store(false)
	s.Require().Equal(http.StatusAccepted, s.serverClient.do(http.MethodPost,
		"/v1/agents/sessions/"+opened.Id+"/responses", CreateResponseRequest{Text: "When?"}, nil))
	recited, _ := s.await(watching, "responded")["text"].(string)

	s.handedOnlyUserMessages(recited)
}

// threadFailsThenAnswers texts the line one message the model fails, then another once the
// model is back.
func (s *FailedTurnSuite) threadFailsThenAnswers() {
	person := s.utils.number()
	s.down.Store(true)
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.line, person, "Is invoice 7 paid?"), time.Now()))
	channel := s.threadChannel(person)
	s.Equal(telnyxMessage{from: s.line, to: person, text: conversation.FailedTurnNotice}, s.took(1)[0].withoutAuthorization())
	s.threadTurnIsFree(channel)

	s.down.Store(false)
	s.Require().Equal(http.StatusOK, s.deliver(s.received(s.line, person, "When?"), time.Now()))
	reply := s.took(2)[1].withoutAuthorization()
	s.Equal(s.line, reply.from)
	s.Equal(person, reply.to)

	s.handedOnlyUserMessages(reply.text)
}

// handedOnlyUserMessages checks that the model received only the two user turns, with no empty
// assistant reply or failure notice from the failed turn in between.
func (s *FailedTurnSuite) handedOnlyUserMessages(recited string) {
	s.Equal("user: Is invoice 7 paid?\nuser: When?", recited)
}
