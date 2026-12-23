package controller

import (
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
)

// madeUpSTT is an stt that names no model or shortcut of the deployment.
const madeUpSTT = "live-chat-stt"

type UnknownSTTSuite struct {
	suite.Suite
	transcriber *sttrouter.Router
}

func TestUnknownSTTSuite(t *testing.T) {
	suite.Run(t, new(UnknownSTTSuite))
}

func (s *UnknownSTTSuite) SetupTest() {
	s.transcriber = liveOnly(s.T())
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

// refusedField is the one field the answer to a session refused on target names, or "" when the
// answer is not UnknownSTT's.
func (s *UnknownSTTSuite) refusedField(request payload.CreateSessionRequest, config *store.AgentConfig, target string) string {
	refused := agent.CheckSTT(s.transcriber, target)
	s.Require().Error(refused)
	answer, ok := UnknownSTT(request, config, refused)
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

func (s *UnknownSTTSuite) TestAnSTTSentInTheRequestIsNamed() {
	request := payload.CreateSessionRequest{Stt: new(madeUpSTT), ConfigId: new("support")}

	s.Equal("stt", s.refusedField(request, voiceConfig("stub/live"), madeUpSTT))
}

func (s *UnknownSTTSuite) TestAModelOverwriteIsNamed() {
	request := payload.CreateSessionRequest{Stt: new("stub/live"),
		ModelOverwrites: &schema.ModelOverwrites{Stt: new(madeUpSTT)}}

	s.Equal("model_overwrites.stt", s.refusedField(request, nil, madeUpSTT))
}

func (s *UnknownSTTSuite) TestTheConfigIDOfAConfigHoldingTheSTTIsNamed() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}

	s.Equal("config_id", s.refusedField(request, voiceConfig(madeUpSTT), madeUpSTT))
}

func (s *UnknownSTTSuite) TestTheAgentOfAConfigHoldingTheSTTIsNamed() {
	request := payload.CreateSessionRequest{Agent: new("support")}

	s.Equal("agent", s.refusedField(request, voiceConfig(madeUpSTT), madeUpSTT))
}

func (s *UnknownSTTSuite) TestTheRoutersDefaultNamesNoFieldThoughAConfigWasNamed() {
	request := payload.CreateSessionRequest{Agent: new("support"), Stt: new("")}

	s.Empty(s.refusedField(request, voiceConfig(""), "en-low-latency"), "no field the caller sent holds the default")
}

func (s *UnknownSTTSuite) TestTheRoutersDefaultNamesNoFieldThoughAConfigIDWasSent() {
	request := payload.CreateSessionRequest{ConfigId: new("cfg_1")}

	s.Empty(s.refusedField(request, voiceConfig(""), "en-low-latency"))
}

func (s *UnknownSTTSuite) TestTheRoutersDefaultNamesNoFieldWhenNothingWasSet() {
	s.Empty(s.refusedField(payload.CreateSessionRequest{}, nil, "en-low-latency"))
}
