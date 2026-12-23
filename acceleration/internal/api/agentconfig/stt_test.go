package agentconfig

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/apierr"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
)

type STTRefusalSuite struct {
	suite.Suite
	transcriber *sttrouter.Router
}

func TestSTTRefusalSuite(t *testing.T) {
	suite.Run(t, new(STTRefusalSuite))
}

func (s *STTRefusalSuite) SetupTest() {
	transcriber, err := sttrouter.New(sttrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{{Provider: "stub", Model: "live", Languages: []string{"en"}, Realtime: true}},
			Retired:   map[string]string{"stub/old": "stub/live"},
		},
		Registry: sttrouter.NewRegistry(), Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)
	s.transcriber = transcriber
}

// madeUpSTT is an stt that names no model or shortcut of the deployment.
const madeUpSTT = "live-chat-stt"

// refusal is the answer STTRefusal gives for the field `at` with the message `message`.
func refusal(at, message string) apierr.APIError {
	return apierr.APIError{Type: apierr.ErrorTypeInvalidRequest, Code: errcode.ValidationFailed,
		Message: "validation failed: " + message + " (body." + at + ")"}.WithExceptionFields(map[string]string{at: message})
}

func (s *STTRefusalSuite) TestAnSTTThatIsRetiredSaysWhatToUseInstead() {
	answer, refused := STTRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "stt", STTOfRequest)

	s.True(refused)
	s.Equal(refusal("stt", `the target "stub/old" is retired: use "stub/live"`), answer)
}

func (s *STTRefusalSuite) TestAnAgentConfigWhoseSTTDoesNotExistIsToldToChangeIt() {
	answer, refused := STTRefusal(agent.CheckSTT(s.transcriber, madeUpSTT), "config_id", STTOfConfig)

	s.True(refused)
	s.Equal(refusal("config_id",
		`the stt model "`+madeUpSTT+`" of the agent config does not exist: change stt in the agent config`), answer)
}

func (s *STTRefusalSuite) TestAnAgentConfigWhoseSTTIsRetiredIsToldWhatToChangeItTo() {
	answer, refused := STTRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "agent", STTOfConfig)

	s.True(refused)
	s.Equal(refusal("agent",
		`the stt model "stub/old" of the agent config is retired: change stt in the agent config to "stub/live"`), answer)
}

func (s *STTRefusalSuite) TestASessionWhoseConfigHoldsAnSTTThatDoesNotExistIsToldToSendOne() {
	answer, refused := STTRefusal(agent.CheckSTT(s.transcriber, madeUpSTT), "stt", STTOfSessionConfig)

	s.True(refused)
	s.Equal(refusal("stt",
		`the stt model "`+madeUpSTT+`" of the agent config does not exist: send stt`), answer)
}

func (s *STTRefusalSuite) TestASessionWhoseConfigHoldsARetiredSTTIsToldWhatToUse() {
	answer, refused := STTRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "stt", STTOfSessionConfig)

	s.True(refused)
	s.Equal(refusal("stt",
		`the stt model "stub/old" of the agent config is retired: send "stub/live" as stt`), answer)
}

func (s *STTRefusalSuite) TestAnotherModelThatDoesNotExistIsNoSTTRefusal() {
	// An llm that does not exist is refused with the same routing error, not wrapped as a transcriber's.
	llm := s.transcriber.Config().CheckTarget("live-chat-llm")
	s.Require().Error(llm)

	_, refused := STTRefusal(fmt.Errorf("the llm model of the session cannot start: %w", llm), "llm", STTOfRequest)

	s.False(refused)
}

func (s *STTRefusalSuite) TestAKnownSTTIsNoRefusal() {
	_, refused := STTRefusal(agent.CheckSTT(s.transcriber, "stub/live"), "stt", STTOfRequest)

	s.False(refused)
}
