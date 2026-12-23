package agent

import "time"

func (s *AgentSuite) TestANativeModelCannotTransferForACallerWhoOnlySpokeToTheAgentBefore() {
	s.onFakeClock(func() {
		s.ringsNative()
		time.Sleep(arrivalTimeout + time.Second)
		before := s.agent
		model := newTakingBackSTS()
		s.joinNative(model.registry(), Options{
			CustomerID: "acme", STSTarget: "openai/gpt-realtime-2", Telephony: s.line,
			Destinations: before.options.Destinations, Tools: before.options.Tools,
		})
		s.agent.Continue(before)

		model.asks("call-2", "transfer", warmTransfer)
		time.Sleep(time.Second)
		_, answers, _ := model.told()
		s.Equal([]string{callerNotAsked}, answers)
		s.Len(s.line.attempted(), 1)

		s.speak(alice)
		model.hears(alice)
		model.asks("call-3", "transfer", warmTransfer)
		s.eventually(func() bool { return len(s.line.attempted()) == 2 }, "the transfer was not dialled again")
	})
}

// The new agent is busy while it owes a reply, since the transfer in progress belongs to the old
// agent.
func (s *AgentSuite) TestAReplyOwedWhileTheAgentBeforeIsInATransferKeepsTheAgentBusy() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		// The first agent is still busy until it has said its last words.
		time.Sleep(time.Second)
		before := s.agent
		s.join(true)
		s.agent.Continue(before)
		for _, a := range []*Agent{before, s.agent} {
			a.mu.Lock()
			a.toolReply, a.pendingTools = true, 1
			a.mu.Unlock()
		}

		s.False(before.Busy())
		s.True(s.agent.Busy())
	})
}
