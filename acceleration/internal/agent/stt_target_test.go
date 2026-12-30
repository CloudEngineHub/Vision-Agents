package agent

import (
	"errors"

	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// madeUpSTT is an stt that names no model or shortcut of the agent's deployment.
const madeUpSTT = "live-chat-stt"

// errConnectFailed is a transcriber that cannot reach its vendor.
var errConnectFailed = errors.New("stub: connect failed")

func (s *AgentSuite) TestAnAgentWhoseTranscriberDoesNotExistIsRefusedOnceWhenItJoins() {
	// An agent with an stt that does not exist is refused when it joins, instead of failing on
	// every frame.
	agent, built := s.buildTranscribing(madeUpSTT)

	err := agent.Join(s.ctx)

	s.Require().ErrorIs(err, routing.ErrRequest, "the caller's to change")
	unknown, ok := errors.AsType[*UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ModelSTT, unknown.Model)
	s.EqualError(err, `the stt model of the session cannot start: the target "`+madeUpSTT+`" does not exist`)
	s.Zero(built.Load(), "nothing was built, so no vendor was dialled")
	s.False(s.edge.joined, "the call was never joined, so no frame is heard and refused")
}

func (s *AgentSuite) TestAMoveOntoATranscriberThatDoesNotExistIsRefusedAndLeavesTheSessionAsItWas() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		alice := stt.Participant{ID: "alice"}
		before := cascadeOnStub
		before.STTTarget = madeUpSTT

		err := s.agent.SetSettings(s.ctx, before)

		unknown, ok := errors.AsType[*UnknownModelError](err)
		s.Require().True(ok, "%v", err)
		s.Equal(ModelSTT, unknown.Model)
		s.hears(w, alice, "hello", 1)
		s.Zero(countOf[ModelsChanged](s.reported()))
	})
}

func (s *AgentSuite) TestAMoveOffSpeechToSpeechOntoATranscriberThatDoesNotExistIsRefused() {
	s.onFakeClock(func() {
		s.joinSwappable()
		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))
		cascade := cascadeOnStub
		cascade.STTTarget = madeUpSTT

		err := s.agent.SetSettings(s.ctx, cascade)

		unknown, ok := errors.AsType[*UnknownModelError](err)
		s.Require().True(ok, "%v", err)
		s.Equal(ModelSTT, unknown.Model)
		s.True(s.agent.Native(), "the session stays on the speech-to-speech model")
	})
}

func (s *AgentSuite) TestAMoveOntoATranscriberThatDoesNotExistOpensNoOtherModel() {
	w := s.joinSwappable()
	moved := Settings{LLMTarget: otherTarget, STTTarget: madeUpSTT, TTSTarget: otherTarget}

	err := s.agent.SetSettings(s.ctx, moved)

	unknown, ok := errors.AsType[*UnknownModelError](err)
	s.Require().True(ok, "%v", err)
	s.Equal(ModelSTT, unknown.Model)
	w.mu.Lock()
	defer w.mu.Unlock()
	s.Zero(w.opens["other"], "no conversation model or flow controller was opened")
	s.Empty(w.models["other"], "so no request was sent to one")
	s.Empty(w.voices["other"], "and no voice was opened")
}

func (s *AgentSuite) TestASessionInWritingMayMoveOntoATranscriberThatDoesNotExist() {
	// A session in writing opens no transcriber, so its stt is left as the caller sets it.
	s.joinText()
	s.agent.mu.Lock()
	moved := s.agent.settingsLocked()
	s.agent.mu.Unlock()
	moved.STTTarget = madeUpSTT

	s.NoError(s.agent.SetSettings(s.ctx, moved))
}

func (s *AgentSuite) TestAnAgentWithAnEmptyTranscriberIsRefusedOnceWhenItJoins() {
	agent, built := s.buildTranscribing("")

	err := agent.Join(s.ctx)

	s.Require().ErrorIs(err, routing.ErrRequest, "the caller's to change")
	s.EqualError(err, "the stt model of the session cannot start: the target must not be empty")
	s.Zero(built.Load(), "nothing was built, so no vendor was dialled")
	s.False(s.edge.joined, "the call was never joined, so no frame is heard and refused")
}

func (s *AgentSuite) TestAMoveOffSpeechToSpeechOntoAnEmptyTranscriberIsRefused() {
	s.onFakeClock(func() {
		w := s.joinSwappable()
		native := cascadeOnStub
		native.STSTarget = "openai/gpt-realtime-2"
		s.Require().NoError(s.agent.SetSettings(s.ctx, native))
		cascade := Settings{LLMTarget: otherTarget, STTTarget: "", TTSTarget: otherTarget}

		err := s.agent.SetSettings(s.ctx, cascade)

		s.Require().ErrorIs(err, routing.ErrRequest, "the caller's to change")
		s.EqualError(err, "the stt model of the session cannot start: the target must not be empty")
		s.True(s.agent.Native(), "the session stays on the speech-to-speech model")
		w.mu.Lock()
		defer w.mu.Unlock()
		s.Zero(w.opens["other"], "no conversation model or flow controller was opened")
		s.Empty(w.voices["other"], "and no voice was opened")
	})
}

func (s *AgentSuite) TestAMoveOntoAnEmptyTranscriberOpensNoOtherModel() {
	w := s.joinSwappable()
	moved := Settings{LLMTarget: otherTarget, STTTarget: "", TTSTarget: otherTarget}

	err := s.agent.SetSettings(s.ctx, moved)

	s.Require().ErrorIs(err, routing.ErrRequest, "the caller's to change")
	s.EqualError(err, "the stt model of the session cannot start: the target must not be empty")
	w.mu.Lock()
	defer w.mu.Unlock()
	s.Zero(w.opens["other"], "no conversation model or flow controller was opened")
	s.Empty(w.models["other"], "so no request was sent to one")
	s.Empty(w.voices["other"], "and no voice was opened")
}
