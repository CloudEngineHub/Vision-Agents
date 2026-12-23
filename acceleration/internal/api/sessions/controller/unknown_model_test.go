package controller

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/schema"
	"github.com/GetStream/Vision-Agents/acceleration/internal/api/sessions/payload"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

// madeUpSTT is an stt that names no model or shortcut of the deployment.
const madeUpSTT = "live-chat-stt"

type UnknownModelSuite struct {
	suite.Suite
	transcriber *sttrouter.Router
	voice       *ttsrouter.Router
}

func TestUnknownModelSuite(t *testing.T) {
	suite.Run(t, new(UnknownModelSuite))
}

func (s *UnknownModelSuite) SetupTest() {
	s.transcriber = liveOnly(s.T())
	s.voice = voiceOnly(s.T())
}

// liveOnly routes one live model and no default shortcut, so a session that sets no stt is
// refused too.
func liveOnly(t *testing.T) *sttrouter.Router {
	transcriber, err := sttrouter.New(sttrouter.Options{
		Config: routing.ModalityConfig{Providers: []routing.ProviderConfig{
			{Provider: "stub", Model: "live", Languages: []string{"en"}, Realtime: true},
		}},
		Registry: sttrouter.NewRegistry(), Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(transcriber.Close)
	return transcriber
}

// voiceOnly routes one voice and no default shortcut, as liveOnly does for the stt.
func voiceOnly(t *testing.T) *ttsrouter.Router {
	voice, err := ttsrouter.New(ttsrouter.Options{
		Config: routing.ModalityConfig{Providers: []routing.ProviderConfig{
			{Provider: "stub", Model: "voice", Languages: []string{"en"}, Realtime: true},
		}},
		Registry: ttsrouter.NewRegistry(), Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	t.Cleanup(voice.Close)
	return voice
}

// refusedField is the one field the answer to a session refused on the stt target names, or ""
// when the answer is not UnknownModel's.
func (s *UnknownModelSuite) refusedField(request payload.CreateSessionRequest, config *store.AgentConfig, target string) string {
	return s.fieldOf(request, config, agent.CheckSTT(s.transcriber, target))
}

// refusedVoiceField is refusedField for a session refused on the tts target.
func (s *UnknownModelSuite) refusedVoiceField(request payload.CreateSessionRequest, config *store.AgentConfig, target string) string {
	return s.fieldOf(request, config, agent.CheckTTS(s.voice, target))
}

func (s *UnknownModelSuite) fieldOf(request payload.CreateSessionRequest, config *store.AgentConfig, refused error) string {
	s.Require().Error(refused)
	answer, ok := UnknownModel(request, config, refused)
	if !ok {
		return ""
	}
	fields := answer.ExceptionFields()
	s.Require().Len(fields, 1, "%v", fields)
	for field := range fields {
		return field
	}
	return ""
}

// voiceConfig is an agent config whose stt is stt.
func voiceConfig(stt string) *store.AgentConfig {
	return &store.AgentConfig{Models: store.AgentModels{STT: stt}}
}

func (s *UnknownModelSuite) TestAnSTTSentInTheRequestIsNamed() {
	request := payload.CreateSessionRequest{Stt: new(madeUpSTT), ConfigId: new("support")}

	s.Equal("stt", s.refusedField(request, voiceConfig("stub/live"), madeUpSTT))
}

func (s *UnknownModelSuite) TestAModelOverwriteIsNamed() {
	request := payload.CreateSessionRequest{Stt: new("stub/live"),
		ModelOverwrites: &schema.ModelOverwrites{Stt: new(madeUpSTT)}}

	s.Equal("model_overwrites.stt", s.refusedField(request, nil, madeUpSTT))
}

func (s *UnknownModelSuite) TestTheConfigIDOfAConfigHoldingTheSTTIsNamed() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}

	s.Equal("config_id", s.refusedField(request, voiceConfig(madeUpSTT), madeUpSTT))
}

func (s *UnknownModelSuite) TestTheAgentOfAConfigHoldingTheSTTIsNamed() {
	request := payload.CreateSessionRequest{Agent: new("support")}

	s.Equal("agent", s.refusedField(request, voiceConfig(madeUpSTT), madeUpSTT))
}

func (s *UnknownModelSuite) TestTheRoutersDefaultNamesNoFieldThoughAConfigWasNamed() {
	request := payload.CreateSessionRequest{Agent: new("support"), Stt: new("")}

	s.Empty(s.refusedField(request, voiceConfig(""), "en-low-latency"), "no field the caller sent holds the default")
}

func (s *UnknownModelSuite) TestTheRoutersDefaultNamesNoFieldThoughAConfigIDWasSent() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}

	s.Empty(s.refusedField(request, voiceConfig(""), "en-low-latency"))
}

func (s *UnknownModelSuite) TestTheRoutersDefaultNamesNoFieldWhenNothingWasSet() {
	s.Empty(s.refusedField(payload.CreateSessionRequest{}, nil, "en-low-latency"))
}

// madeUpTTS is a tts that names no model or shortcut of the deployment.
const madeUpTTS = "cartesia/sonic-3"

// speakingConfig is an agent config whose stt is the live model and whose tts is tts.
func speakingConfig(tts string) *store.AgentConfig {
	return &store.AgentConfig{Models: store.AgentModels{STT: "stub/live", TTS: tts}}
}

func (s *UnknownModelSuite) TestATTSSentInTheRequestIsNamed() {
	request := payload.CreateSessionRequest{Tts: new(madeUpTTS), ConfigId: new("support")}

	s.Equal("tts", s.refusedVoiceField(request, speakingConfig("stub/voice"), madeUpTTS))
}

func (s *UnknownModelSuite) TestAModelOverwriteOfTheTTSIsNamed() {
	request := payload.CreateSessionRequest{Tts: new("stub/voice"),
		ModelOverwrites: &schema.ModelOverwrites{Tts: new(madeUpTTS)}}

	s.Equal("model_overwrites.tts", s.refusedVoiceField(request, nil, madeUpTTS))
}

func (s *UnknownModelSuite) TestTheConfigIDOfAConfigHoldingTheTTSIsNamed() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}

	s.Equal("config_id", s.refusedVoiceField(request, speakingConfig(madeUpTTS), madeUpTTS))
}

func (s *UnknownModelSuite) TestTheAgentOfAConfigHoldingTheTTSIsNamed() {
	request := payload.CreateSessionRequest{Agent: new("support")}

	s.Equal("agent", s.refusedVoiceField(request, speakingConfig(madeUpTTS), madeUpTTS))
}

func (s *UnknownModelSuite) TestATTSHoldingTheNameOfAKnownSTTIsNamedAsTheTTS() {
	request := payload.CreateSessionRequest{Stt: new("stub/live"), Tts: new("stub/live"),
		ModelOverwrites: &schema.ModelOverwrites{Stt: new("stub/live")}}

	s.Equal("tts", s.refusedVoiceField(request, nil, "stub/live"))
}

func (s *UnknownModelSuite) TestAnSTTHoldingTheNameOfAKnownTTSIsNamedAsTheSTT() {
	request := payload.CreateSessionRequest{Stt: new("stub/voice"), Tts: new("stub/voice"),
		ModelOverwrites: &schema.ModelOverwrites{Tts: new("stub/voice")}}

	s.Equal("stt", s.refusedField(request, nil, "stub/voice"))
}

func (s *UnknownModelSuite) TestTheRoutersDefaultTTSNamesNoFieldThoughTheConfigsSTTHasItsName() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}
	config := &store.AgentConfig{Models: store.AgentModels{STT: "en-low-latency"}}

	s.Empty(s.refusedVoiceField(request, config, "en-low-latency"), "the config holds no tts")
}

func (s *UnknownModelSuite) TestATargetThatNoSpeechCheckRefusedNamesNoField() {
	// Only an UnknownModelError says which model was refused, so a bare routing refusal names no field.
	refused := fmt.Errorf("the tts model of the session cannot start: %w", s.voice.Config().CheckTarget(madeUpTTS))
	request := payload.CreateSessionRequest{Tts: new(madeUpTTS)}

	_, ok := UnknownModel(request, nil, refused)

	s.False(ok)
}
