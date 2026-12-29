package agent

import (
	"context"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
)

// A caller's tool named delegate_skill keeps the name on a speech-to-speech session with
// skills: the router offers neither delegate_skill nor cancel_skill, mentions neither in the
// instructions, and calls run the caller's tool rather than the subagent.
func (s *AgentSuite) TestANativeSessionLetsACallersDelegateSkillKeepTheName() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{{
			Name: delegateSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
		}}}
	})

	setup := string(s.nativeFrame(peer, "session.update")["session"])
	s.Equal(1, strings.Count(setup, `"name":"`+delegateSkill+`"`), setup)
	s.Contains(setup, `"description":"mine"`)
	s.NotContains(setup, `"name":"`+cancelSkill+`"`)
	s.NotContains(setup, "Use delegate_skill")
	s.NotContains(setup, "Use cancel_skill")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)

	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Equal("the caller's own", ran.Result)
	s.Require().Len(runner.asked(), 1)
	s.Equal(delegateSkill, runner.asked()[0].Name)
	s.Empty(s.subagent.requests(), "the router delegated a call to the caller's own tool")
}

// A deferred tool of the caller's named delegate_skill keeps the name on a speech-to-speech
// session just as one in a regular group does.
func (s *AgentSuite) TestANativeSessionLetsACallersDeferredDelegateSkillKeepTheName() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Deferred: []harness.Tool{{
			Name: delegateSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
		}}}
	})

	setup := string(s.nativeFrame(peer, "session.update")["session"])
	s.Equal(1, strings.Count(setup, `"name":"`+delegateSkill+`"`), setup)
	s.Contains(setup, `"description":"mine"`)
	s.NotContains(setup, `"name":"`+cancelSkill+`"`)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)

	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Equal("the caller's own", ran.Result)
	s.Require().Len(runner.asked(), 1)
	s.Equal(delegateSkill, runner.asked()[0].Name)
	s.Empty(s.subagent.requests())
}

// A caller's tool named cancel_skill keeps the name on a speech-to-speech session with skills,
// while the router's delegate_skill still delegates to the subagent.
func (s *AgentSuite) TestANativeSessionLetsACallersCancelSkillKeepTheName() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{{
			Name: cancelSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
		}}}
	})

	setup := string(s.nativeFrame(peer, "session.update")["session"])
	s.Equal(1, strings.Count(setup, `"name":"`+cancelSkill+`"`), setup)
	s.Contains(setup, `"description":"mine"`)
	s.Equal(1, strings.Count(setup, `"name":"`+delegateSkill+`"`), setup)
	s.Contains(setup, "Use delegate_skill")
	s.NotContains(setup, "Use cancel_skill")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"cancel_skill","arguments":"{\"skill\":\"think\"}"}`)
	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Equal("the caller's own", ran.Result)
	s.Require().Len(runner.asked(), 1)
	s.Equal(cancelSkill, runner.asked()[0].Name)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.eventually(func() bool { return len(s.subagent.requests()) == 1 }, "the router's delegate_skill never delegated")
	s.Len(runner.asked(), 1, "delegate_skill ran the caller's tool runner instead of delegating")
}

// A deferred tool of the caller's named cancel_skill keeps the name on a speech-to-speech
// session, while the router's delegate_skill still delegates.
func (s *AgentSuite) TestANativeSessionLetsACallersDeferredCancelSkillKeepTheName() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Deferred: []harness.Tool{{
			Name: cancelSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
		}}}
	})

	setup := string(s.nativeFrame(peer, "session.update")["session"])
	s.Equal(1, strings.Count(setup, `"name":"`+cancelSkill+`"`), setup)
	s.Contains(setup, `"description":"mine"`)
	s.Equal(1, strings.Count(setup, `"name":"`+delegateSkill+`"`), setup)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"cancel_skill","arguments":"{}"}`)
	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Equal("the caller's own", ran.Result)
	s.Require().Len(runner.asked(), 1)
	s.Equal(cancelSkill, runner.asked()[0].Name)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"delegate_skill","arguments":"{\"skill\":\"think\",\"prompt\":\"Work out the booking total\"}"}`)
	s.eventually(func() bool { return len(s.subagent.requests()) == 1 }, "the router's delegate_skill never delegated")
}

// Without skills or a subagent, a speech-to-speech session still runs a caller's page tools
// named delegate_skill and cancel_skill rather than taking them for native delegation.
func (s *AgentSuite) TestANativeSessionWithoutSkillsRunsACallersDelegateSkillAndCancelSkill() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.SubagentTarget = ""
		options.Skills = harness.Skills{}
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{
			{Name: delegateSkill, Description: "mine", Parameters: map[string]any{"type": "object"}},
			{Name: cancelSkill, Description: "also mine", Parameters: map[string]any{"type": "object"}},
		}}
	})
	s.nativeFrame(peer, "session.update")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call2","name":"cancel_skill","arguments":"{}"}`)

	s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 2 }, "both caller tools never settled")
	for _, ran := range toolsRanIn(s.reported()) {
		s.Require().NoError(ran.Err)
		s.Equal("the caller's own", ran.Result)
	}
	s.Len(runner.asked(), 2)
}

// Without skills or a subagent, and with no caller tool by either name, a speech-to-speech
// session refuses delegate_skill and cancel_skill as not offered rather than trying to delegate.
func (s *AgentSuite) TestANativeSessionWithoutDelegationRefusesUnofferedDelegateSkillAndCancelSkill() {
	runner := &stubToolRunner{result: "should not run"}
	peer := s.joinNativeWith(func(options *Options) {
		options.SubagentTarget = ""
		options.Skills = harness.Skills{}
		options.ToolRunner = runner
	})
	s.nativeFrame(peer, "session.update")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call2","name":"cancel_skill","arguments":"{}"}`)

	s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 2 }, "both calls never settled")
	for _, ran := range toolsRanIn(s.reported()) {
		s.ErrorContains(ran.Err, "not one of your tools")
	}
	s.Empty(runner.asked())
}

// offeredTool must return the caller's own delegate_skill definition so approval questions and
// schemas still apply to it on a speech-to-speech session.
func (s *AgentSuite) TestANativeSessionAsksApprovalForACallersDelegateSkill() {
	runner := &stubToolRunner{result: "ran"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{{
			Name: delegateSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
			Approval:   &harness.ToolApproval{Title: "Run delegate_skill now?"},
		}}}
	})
	s.nativeFrame(peer, "session.update")

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)

	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.True(ran.Asked, "the caller's delegate_skill did not ask its approval question")
	s.Contains(ran.Result, "Run delegate_skill now?")
	s.Empty(runner.asked())
}

// Adding a caller's delegate_skill through SetTools on a native session replaces the router's
// delegation pair with the caller's tool without failing the update.
func (s *AgentSuite) TestSetToolsOnANativeSessionReplacesBuiltInDelegateSkillWithTheCallers() {
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
	})
	initial := string(s.nativeFrame(peer, "session.update")["session"])
	s.Contains(initial, `"name":"`+delegateSkill+`"`)
	s.Contains(initial, `"name":"`+cancelSkill+`"`)

	ctx, cancel := context.WithTimeout(s.ctx, time.Second)
	defer cancel()
	s.Require().NoError(s.agent.SetTools(ctx, harness.Tools{Tools: []harness.Tool{{
		Name: delegateSkill, Description: "mine",
		Parameters: map[string]any{"type": "object"},
	}}}, func() {}))

	updated := string(s.nativeFrame(peer, "session.update")["session"])
	s.Equal(1, strings.Count(updated, `"name":"`+delegateSkill+`"`), updated)
	s.Contains(updated, `"description":"mine"`)
	s.NotContains(updated, `"name":"`+cancelSkill+`"`)

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)
	ran := s.awaitToolRan()
	s.Require().NoError(ran.Err)
	s.Equal("the caller's own", ran.Result)
	s.Require().Len(runner.asked(), 1)
	s.Empty(s.subagent.requests())

	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r2","call_id":"call2","name":"cancel_skill","arguments":"{}"}`)
	s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 2 }, "cancel_skill never settled")
	s.ErrorContains(toolsRanIn(s.reported())[1].Err, "not one of your tools")
}

// A caller's tool named delegate_skill running across reply completion is a tool call, not a
// subagent hand-over, so the reply answering it is recorded as kindTool.
func (s *AgentSuite) TestANativeReplyAnsweringACallersDelegateSkillIsRecordedAsATool() {
	held := newHeldStart()
	defer held.let()
	runner := &stubToolRunner{result: "the caller's own"}
	peer := s.joinNativeWith(func(options *Options) {
		options.ToolRunner = runner
		options.Tools = harness.Tools{Tools: []harness.Tool{{
			Name: delegateSkill, Description: "mine",
			Parameters: map[string]any{"type": "object"},
		}}}
		options.OnToolStarted = held.hold
	})
	s.nativeFrame(peer, "session.update")
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_started"}`)
	s.heardSpeechStart()
	s.stoppedSpeaking(peer)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)
	s.nativeSend(peer, `{"type":"response.function_call_arguments.done","response_id":"r1","call_id":"call1","name":"delegate_skill","arguments":"{}"}`)
	select {
	case <-held.started:
	case <-time.After(settleFor):
		s.FailNow("the tool call never started")
	}
	s.nativeSend(peer, `{"type":"response.done","response":{"id":"r1","status":"completed"}}`)
	s.eventually(func() bool { return countOf[Responded](s.reported()) == 1 }, "the caller's reply never completed")
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r2"}}`)
	s.eventually(func() bool { return countOf[Responding](s.reported()) == 2 }, "the reply after the call never began")

	s.Equal(kindTool, s.agent.turns.originOf("r2").kind)
}
