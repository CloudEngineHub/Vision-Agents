package session

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
)

// madeUpSTT is an stt that names no model or shortcut of the manager's deployment.
const madeUpSTT = "live-chat-stt"

// recordingSTT is a model that serves recordings only, when the suite hears recordings.
const (
	recordingModel = "stub-batch"
	recordingSTT   = "stub/" + recordingModel
)

// voiceOn is a voice session on a call whose transcriber is stt.
func voiceOn(stt string) Spec {
	return Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme",
		LLMTarget: "en-low-latency", STTTarget: stt, TTSTarget: "en-low-latency"}
}

func (s *SessionSuite) TestAVoiceSessionWhoseTranscriberDoesNotExistIsRefusedBeforeItJoinsItsCall() {
	s.manages()

	_, err := s.manager.Create(s.ctx, voiceOn(madeUpSTT))

	unknown, ok := errors.AsType[*agent.UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(agent.ModelSTT, unknown.Model)
	s.ErrorIs(err, routing.ErrRequest, "the caller's to change")
	s.Empty(s.edges, "no call was joined")
}

func (s *SessionSuite) TestAModelOverwriteOntoATranscriberThatDoesNotExistIsRefused() {
	s.manages()
	spec := voiceOn("en-low-latency")
	spec.ModelOverwrites = store.ModelOverwrites{STT: madeUpSTT}

	_, err := s.manager.Create(s.ctx, spec)

	unknown, ok := errors.AsType[*agent.UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(agent.ModelSTT, unknown.Model)
	s.Empty(s.edges)
}

func (s *SessionSuite) TestASessionThatOpensNoTranscriberMayNameOneThatDoesNotExist() {
	// Both sessions start, because neither opens a transcriber.
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	written := Spec{Origin: OriginBackend, Text: true, CustomerID: "acme", LLMTarget: "en-low-latency",
		STTTarget: madeUpSTT}
	native := voiceOn(madeUpSTT)
	native.STSTarget = "en-low-latency"

	for name, spec := range map[string]Spec{"written": written, "native": native} {
		created, err := s.manager.Create(s.ctx, spec)
		s.Require().NoError(err, name)
		s.Require().NoError(created.Close(), name)
	}
}

func (s *SessionSuite) TestAVoiceSessionThatSetsNoSTTIsRefusedBeforeItJoinsWhenTheDeploymentHasNoDefault() {
	s.hearsNoDefault = true
	s.manages()

	_, err := s.manager.Create(s.ctx, voiceOn(""))

	unknown, ok := errors.AsType[*routing.UnknownTargetError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(defaultSTTTarget, unknown.Target)
	s.Empty(s.edges, "no call was joined")
}

func (s *SessionSuite) TestAVoiceSessionPinnedToABatchTranscriberIsRefusedBeforeItJoinsItsCall() {
	s.hearsRecordings = true
	s.manages()

	_, err := s.manager.Create(s.ctx, voiceOn(recordingSTT))

	s.EqualError(err, `the stt model of the session cannot start: the model "`+recordingSTT+`" is a batch model for `+
		`recordings: for a live call, use "stub/stub-model"`)
	s.ErrorIs(err, routing.ErrRequest, "the caller's to change")
	_, unknown := errors.AsType[*agent.UnknownModelError](err)
	s.False(unknown, "the model exists, so the refusal keeps the text a voice start gives")
	s.Empty(s.edges, "no call was joined")
}

func (s *SessionSuite) TestCheckVoiceModelsRefusesATranscriberThatCouldNeverStart() {
	s.hearsRecordings = true
	s.manages()

	s.Error(s.manager.CheckVoiceModels(voiceOn(madeUpSTT)), "a model that does not exist")
	s.Error(s.manager.CheckVoiceModels(voiceOn(recordingSTT)), "a model that serves recordings only")
	s.NoError(s.manager.CheckVoiceModels(voiceOn("stub/stub-model")), "a live model")
	s.NoError(s.manager.CheckVoiceModels(voiceOn("")), "the router picks")
}

func (s *SessionSuite) TestCheckVoiceModelsPassesASpecThatOpensNoTranscriber() {
	s.hearsRecordings = true
	s.manages()
	native := voiceOn(madeUpSTT)
	native.STSTarget = "en-low-latency"

	for _, target := range []string{madeUpSTT, recordingSTT} {
		written := voiceOn(target)
		written.Text = true
		s.NoError(s.manager.CheckVoiceModels(written), "in writing: %s", target)
	}
	s.NoError(s.manager.CheckVoiceModels(native), "speech to speech")
}

func (s *SessionSuite) TestMovingOffSpeechToSpeechWithAnEmptySTTFillsTheDefaultAndHearsTheCaller() {
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	created, err := s.manager.Create(s.ctx, Spec{
		Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	none, cascade := "", "en-low-latency"
	s.Require().NoError(created.SetSettings(s.ctx, Settings{
		STS: &none, STT: &none, LLM: &cascade, TTS: &cascade,
	}))

	s.Equal("cascade", created.Mode())
	s.Equal(defaultSTTTarget, created.Spec().STTTarget)
	s.hears(created)
}

func (s *SessionSuite) TestMovingOffSpeechToSpeechWithoutSendingSTTFillsTheDefaultAndHearsTheCaller() {
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	created, err := s.manager.Create(s.ctx, Spec{
		Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	none, cascade := "", "en-low-latency"
	s.Require().NoError(created.SetSettings(s.ctx, Settings{
		STS: &none, LLM: &cascade, TTS: &cascade,
	}))

	s.Equal("cascade", created.Mode())
	s.Equal(defaultSTTTarget, created.Spec().STTTarget)
	s.hears(created)
}

func (s *SessionSuite) TestMovingOffSpeechToSpeechWithEmptySTTAndTTSFillsBothDefaults() {
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	created, err := s.manager.Create(s.ctx, Spec{
		Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	none, cascade := "", "en-low-latency"
	s.Require().NoError(created.SetSettings(s.ctx, Settings{
		STS: &none, STT: &none, TTS: &none, LLM: &cascade,
	}))

	s.Equal("cascade", created.Mode())
	s.Equal(defaultSTTTarget, created.Spec().STTTarget)
	s.Equal(defaultTTSTarget, created.Spec().TTSTarget)
	s.hears(created)
}

func (s *SessionSuite) TestMovingOffSpeechToSpeechWithAnEmptySTTIsRefusedWhenTheDeploymentHasNoDefault() {
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.hearsNoDefault = true
	s.manages()
	created, err := s.manager.Create(s.ctx, Spec{
		Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency",
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = created.Close() })

	none, cascade := "", "en-low-latency"
	err = created.SetSettings(s.ctx, Settings{
		STS: &none, STT: &none, LLM: &cascade, TTS: &cascade,
	})

	unknownModel, ok := errors.AsType[*agent.UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(agent.ModelSTT, unknownModel.Model)
	unknownTarget, ok := errors.AsType[*routing.UnknownTargetError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(defaultSTTTarget, unknownTarget.Target)
	s.Equal("native", created.Mode(), "the session stays on its speech-to-speech model")
}
