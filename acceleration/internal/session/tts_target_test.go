package session

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// madeUpTTS is a tts that names no model or shortcut of the manager's deployment.
const madeUpTTS = "cartesia/sonic-3"

// speakingOn is a voice session on a call whose voice is tts.
func speakingOn(tts string) Spec {
	spec := voiceOn("en-low-latency")
	spec.TTSTarget = tts
	return spec
}

// refusedModel is the model of an UnknownModelError in err, or "" when err is none.
func refusedModel(err error) string {
	unknown, ok := errors.AsType[*agent.UnknownModelError](err)
	if !ok {
		return ""
	}
	return unknown.Model
}

func (s *SessionSuite) TestAVoiceSessionWhoseVoiceDoesNotExistIsRefusedBeforeItJoinsItsCall() {
	s.manages()

	_, err := s.manager.Create(s.ctx, speakingOn(madeUpTTS))

	s.Equal(agent.ModelTTS, refusedModel(err), "%v", err)
	s.ErrorIs(err, routing.ErrRequest, "the caller's to change")
	s.Empty(s.edges, "no call was joined")
}

func (s *SessionSuite) TestAModelOverwriteOntoAVoiceThatDoesNotExistIsRefused() {
	s.manages()
	spec := speakingOn("en-low-latency")
	spec.ModelOverwrites = store.ModelOverwrites{TTS: madeUpTTS}

	_, err := s.manager.Create(s.ctx, spec)

	s.Equal(agent.ModelTTS, refusedModel(err), "%v", err)
	s.Empty(s.edges)
}

func (s *SessionSuite) TestAVoiceSessionWhoseTranscriberAndVoiceDoNotExistIsRefusedForItsTranscriber() {
	s.manages()
	spec := speakingOn(madeUpTTS)
	spec.STTTarget = madeUpSTT

	_, err := s.manager.Create(s.ctx, spec)

	s.Equal(agent.ModelSTT, refusedModel(err), "the stt is checked first: %v", err)
}

func (s *SessionSuite) TestASessionInWritingMayNameAVoiceThatDoesNotExist() {
	s.manages()
	written := Spec{Origin: OriginBackend, Text: true, CustomerID: "acme", LLMTarget: "en-low-latency",
		TTSTarget: madeUpTTS}

	created, err := s.manager.Create(s.ctx, written)

	s.Require().NoError(err)
	s.Require().NoError(created.Close())
}

func (s *SessionSuite) TestASpeechToSpeechSessionMayNameAVoiceThatDoesNotExist() {
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	native := speakingOn(madeUpTTS)
	native.STSTarget = "en-low-latency"

	created, err := s.manager.Create(s.ctx, native)

	s.Require().NoError(err)
	s.Require().NoError(created.Close())
}

func (s *SessionSuite) TestAVoiceSessionThatSetsNoTTSIsRefusedBeforeItJoinsWhenTheDeploymentHasNoDefault() {
	s.speaksNoDefault = true
	s.manages()

	_, err := s.manager.Create(s.ctx, speakingOn(""))

	unknown, ok := errors.AsType[*routing.UnknownTargetError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(defaultTTSTarget, unknown.Target)
	s.Equal(agent.ModelTTS, refusedModel(err))
	s.Empty(s.edges, "no call was joined")
}

func (s *SessionSuite) TestCheckVoiceModelsRefusesAVoiceThatDoesNotExist() {
	s.manages()

	s.Equal(agent.ModelTTS, refusedModel(s.manager.CheckVoiceModels(speakingOn(madeUpTTS))), "a model that does not exist")
	s.NoError(s.manager.CheckVoiceModels(speakingOn("stub/stub-model")), "a model the router has")
	s.NoError(s.manager.CheckVoiceModels(speakingOn("")), "the router picks")
}

func (s *SessionSuite) TestCheckVoiceModelsPassesASpecThatOpensNoVoice() {
	s.manages()
	written := speakingOn(madeUpTTS)
	written.Text = true
	native := speakingOn(madeUpTTS)
	native.STSTarget = "en-low-latency"

	s.NoError(s.manager.CheckVoiceModels(written), "in writing")
	s.NoError(s.manager.CheckVoiceModels(native), "speech to speech")
}

func (s *SessionSuite) TestCheckVoiceModelsLeavesTheVoiceToCreateOnADeploymentWithNoTTSRouter() {
	s.manages()
	s.manager.options.TTS = nil

	s.NoError(s.manager.CheckVoiceModels(speakingOn(madeUpTTS)))
}
