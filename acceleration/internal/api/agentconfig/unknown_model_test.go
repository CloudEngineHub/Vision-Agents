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
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

type ModelRefusalSuite struct {
	suite.Suite
	transcriber *sttrouter.Router
	voice       *ttsrouter.Router
}

func TestModelRefusalSuite(t *testing.T) {
	suite.Run(t, new(ModelRefusalSuite))
}

func (s *ModelRefusalSuite) SetupTest() {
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
	voice, err := ttsrouter.New(ttsrouter.Options{
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: "stub", Model: "voice", Languages: []string{"en"}, Realtime: true},
				{Provider: "stub", Model: "recorded-voice", Languages: []string{"en"}},
			},
			Retired: map[string]string{"stub/old-voice": "stub/voice"},
		},
		Registry: ttsrouter.NewRegistry(), Logger: slog.New(slog.DiscardHandler),
	})
	s.Require().NoError(err)
	s.T().Cleanup(voice.Close)
	s.voice = voice
}

// madeUpSTT is an stt that names no model or shortcut of the deployment.
const madeUpSTT = "live-chat-stt"

// refusal is the answer ModelRefusal gives for the field `at` with the message `message`.
func refusal(at, message string) apierr.APIError {
	return apierr.APIError{Type: apierr.ErrorTypeInvalidRequest, Code: errcode.ValidationFailed,
		Message: "validation failed: " + message + " (body." + at + ")"}.WithExceptionFields(map[string]string{at: message})
}

func (s *ModelRefusalSuite) TestAnSTTThatIsRetiredSaysWhatToUseInstead() {
	answer, refused := ModelRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "stt", ModelOfRequest)

	s.True(refused)
	s.Equal(refusal("stt", `the target "stub/old" is retired: use "stub/live"`), answer)
}

func (s *ModelRefusalSuite) TestAnAgentConfigWhoseSTTDoesNotExistIsToldToChangeIt() {
	answer, refused := ModelRefusal(agent.CheckSTT(s.transcriber, madeUpSTT), "config_id", ModelOfConfig)

	s.True(refused)
	s.Equal(refusal("config_id",
		`the stt model "`+madeUpSTT+`" of the agent config does not exist: change stt in the agent config`), answer)
}

func (s *ModelRefusalSuite) TestAnAgentConfigWhoseSTTIsRetiredIsToldWhatToChangeItTo() {
	answer, refused := ModelRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "agent", ModelOfConfig)

	s.True(refused)
	s.Equal(refusal("agent",
		`the stt model "stub/old" of the agent config is retired: change stt in the agent config to "stub/live"`), answer)
}

func (s *ModelRefusalSuite) TestASessionHoldsAnSTTThatDoesNotExistIsToldToSendOne() {
	answer, refused := ModelRefusal(agent.CheckSTT(s.transcriber, madeUpSTT), "stt", ModelOfSession)

	s.True(refused)
	s.Equal(refusal("stt",
		`the stt model "`+madeUpSTT+`" of the session does not exist: send stt`), answer)
}

func (s *ModelRefusalSuite) TestASessionHoldsARetiredSTTIsToldWhatToUse() {
	answer, refused := ModelRefusal(agent.CheckSTT(s.transcriber, "stub/old"), "stt", ModelOfSession)

	s.True(refused)
	s.Equal(refusal("stt",
		`the stt model "stub/old" of the session is retired: send "stub/live" as stt`), answer)
}

func (s *ModelRefusalSuite) TestAnotherModelThatDoesNotExistIsNoModelRefusal() {
	// An llm that does not exist is refused with the same routing error, not wrapped as a transcriber's.
	llm := s.transcriber.Config().CheckTarget("live-chat-llm")
	s.Require().Error(llm)

	_, refused := ModelRefusal(fmt.Errorf("the llm model of the session cannot start: %w", llm), "llm", ModelOfRequest)

	s.False(refused)
}

func (s *ModelRefusalSuite) TestAKnownSTTIsNoRefusal() {
	_, refused := ModelRefusal(agent.CheckSTT(s.transcriber, "stub/live"), "stt", ModelOfRequest)

	s.False(refused)
}

// madeUpTTS is a tts that names no model or shortcut of the deployment.
const madeUpTTS = "cartesia/sonic-3"

func (s *ModelRefusalSuite) TestATTSThatDoesNotExistIsRefusedOnItsField() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, madeUpTTS), "model_overwrites.tts", ModelOfRequest)

	s.True(refused)
	s.Equal(refusal("model_overwrites.tts", `the target "`+madeUpTTS+`" does not exist`), answer)
}

func (s *ModelRefusalSuite) TestAnAgentConfigWhoseTTSDoesNotExistIsToldToChangeTTS() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, madeUpTTS), "config_id", ModelOfConfig)

	s.True(refused)
	s.Equal(refusal("config_id",
		`the tts model "`+madeUpTTS+`" of the agent config does not exist: change tts in the agent config`), answer)
}

func (s *ModelRefusalSuite) TestAnAgentConfigWhoseTTSIsRetiredIsToldWhatToChangeTTSTo() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, "stub/old-voice"), "agent", ModelOfConfig)

	s.True(refused)
	s.Equal(refusal("agent",
		`the tts model "stub/old-voice" of the agent config is retired: change tts in the agent config to "stub/voice"`), answer)
}

func (s *ModelRefusalSuite) TestASessionHoldsATTSThatDoesNotExistIsToldToSendTTS() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, madeUpTTS), "tts", ModelOfSession)

	s.True(refused)
	s.Equal(refusal("tts",
		`the tts model "`+madeUpTTS+`" of the session does not exist: send tts`), answer)
}

func (s *ModelRefusalSuite) TestASessionHoldsARetiredTTSIsToldWhatToSendAsTTS() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, "stub/old-voice"), "tts", ModelOfSession)

	s.True(refused)
	s.Equal(refusal("tts",
		`the tts model "stub/old-voice" of the session is retired: send "stub/voice" as tts`), answer)
}

func (s *ModelRefusalSuite) TestAKnownTTSIsNoRefusal() {
	_, refused := ModelRefusal(agent.CheckTTS(s.voice, "stub/voice"), "tts", ModelOfRequest)

	s.False(refused)
}

func (s *ModelRefusalSuite) TestAVoiceForRecordingsOnlyIsNoRefusal() {
	// Only a tts that does not exist is refused: the load benchmark speaks through mock/mock-tts,
	// which is not marked realtime.
	s.NoError(agent.CheckTTS(s.voice, "stub/recorded-voice"))
}

func (s *ModelRefusalSuite) TestAVendorAloneIsNoTTS() {
	answer, refused := ModelRefusal(agent.CheckTTS(s.voice, "stub"), "tts", ModelOfRequest)

	s.True(refused)
	s.Equal(refusal("tts", `the target "stub" does not exist`), answer)
}
