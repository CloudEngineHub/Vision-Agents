package agent

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// madeUpTTS is a tts that names no model or shortcut of the agent's deployment.
const madeUpTTS = "cartesia/sonic-3"

// refusedVoice asserts that err refuses the voice of the session, as a CheckTTS refusal.
func (s *AgentSuite) refusedVoice(err error) {
	s.Require().ErrorIs(err, routing.ErrRequest, "the caller's to change")
	unknown, ok := errors.AsType[*UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ModelTTS, unknown.Model)
}

func (s *AgentSuite) TestAnAgentWhoseVoiceDoesNotExistIsRefusedBeforeItOpensAModel() {
	agent, _ := s.buildSpeaking("en-low-latency", madeUpTTS)

	err := agent.Join(s.ctx)

	s.refusedVoice(err)
	s.EqualError(err, `the tts model of the session cannot start: the target "`+madeUpTTS+`" does not exist`)
	s.Empty(s.builtIn.of(routing.LLM), "no conversation model or flow controller was opened")
	s.False(s.edge.joined, "the call was never joined")
}

func (s *AgentSuite) TestAnAgentWhoseTranscriberAndVoiceDoNotExistIsRefusedForItsTranscriber() {
	agent, _ := s.buildSpeaking(madeUpSTT, madeUpTTS)

	err := agent.Join(s.ctx)

	unknown, ok := errors.AsType[*UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ModelSTT, unknown.Model, "the stt is checked first")
}

func (s *AgentSuite) TestAMoveOntoAVoiceThatDoesNotExistIsRefusedAndLeavesTheSessionAsItWas() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		moved := cascadeOnStub
		moved.TTSTarget = madeUpTTS

		err := s.agent.SetSettings(s.ctx, moved)

		s.refusedVoice(err)
		s.hears(w, alice, "hello", 1)
		s.Zero(countOf[ModelsChanged](s.reported()))
		s.agent.mu.Lock()
		defer s.agent.mu.Unlock()
		s.Equal("stub/stub-model", s.agent.settingsLocked().TTSTarget)
	})
}

func (s *AgentSuite) TestAMoveOntoAVoiceThatDoesNotExistOpensNoOtherModel() {
	w := s.joinSwappable()
	moved := Settings{LLMTarget: otherTarget, STTTarget: otherTarget, TTSTarget: madeUpTTS}
	transcribers := w.opened()

	err := s.agent.SetSettings(s.ctx, moved)

	s.refusedVoice(err)
	w.mu.Lock()
	defer w.mu.Unlock()
	s.Zero(w.opens["other"], "no conversation model or flow controller was opened")
	s.Empty(w.models["other"], "so no request was sent to one")
	s.Len(w.ears, transcribers, "and no transcriber was tried")
}

func (s *AgentSuite) TestAMoveOffSpeechToSpeechOntoAVoiceThatDoesNotExistIsRefused() {
	s.onFakeClock(func() {
		s.joinSwappable()
		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))
		cascade := cascadeOnStub
		cascade.TTSTarget = madeUpTTS

		err := s.agent.SetSettings(s.ctx, cascade)

		s.refusedVoice(err)
		s.True(s.agent.Native(), "the session stays on the speech-to-speech model")
	})
}

func (s *AgentSuite) TestASessionInWritingMayMoveOntoAVoiceThatDoesNotExist() {
	// A session in writing opens no voice, so its tts is left as the caller sets it.
	s.joinText()
	s.agent.mu.Lock()
	moved := s.agent.settingsLocked()
	s.agent.mu.Unlock()
	moved.TTSTarget = madeUpTTS

	s.NoError(s.agent.SetSettings(s.ctx, moved))
}

func (s *AgentSuite) TestAMoveOfTheVoiceAloneKeepsAVoiceTheRouterHas() {
	w := s.joinSwappable()
	moved := cascadeOnStub
	moved.Voice = "another-voice"

	s.Require().NoError(s.agent.SetSettings(s.ctx, moved))

	w.mu.Lock()
	defer w.mu.Unlock()
	s.Len(w.voices["stub"], 2, "the voice was opened again on the same tts")
}

func (s *AgentSuite) TestAMoveOntoATranscriberAndAVoiceThatDoNotExistIsRefusedForItsTranscriber() {
	s.joinSwappable()
	moved := cascadeOnStub
	moved.STTTarget = madeUpSTT
	moved.TTSTarget = madeUpTTS

	err := s.agent.SetSettings(s.ctx, moved)

	unknown, ok := errors.AsType[*UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ModelSTT, unknown.Model, "the stt is checked first")
}
