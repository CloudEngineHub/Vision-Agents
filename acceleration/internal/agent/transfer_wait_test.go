package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stsrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

const (
	salesNumber  = "+15550001111"
	aliceSummary = "Alice needs a refund on order 12."
	warmTransfer = `{"destination":"Sales","summary":"` + aliceSummary + `"}`

	inYourOwnWords    = "Tell the caller, in your own words."
	mayTryAgain       = "You can try again if the caller wants you to. " + inYourOwnWords
	unansweredText    = "That did not work: nobody answered the transfer, so you are still on the call with the caller. "
	nobodyAnswered    = unansweredText + mayTryAgain
	leftTheCall       = "you have left the call"
	anotherInProgress = "That did not work: another transfer in this conversation is still in progress. " +
		"You cannot start a new one until it ends. Tell the caller, in your own words."

	stillRinging = "That did not work: the phone from the last transfer may still be ringing. " +
		"Wait a minute before you start a new transfer. Tell the caller, in your own words."
	callerNotAsked = "That did not work: the last transfer did not finish, and the caller has not spoken since. " +
		"Say what happened and ask what they want before you try again. Tell the caller, in your own words."
	noMoreTransfers = "3 transfers in this conversation did not finish, so you cannot start another one. " +
		"Offer the caller something else. Tell the caller, in your own words."
	tooManyUnfinished = "That did not work: " + noMoreTransfers
	lastUnanswered    = unansweredText + noMoreTransfers

	introductionCut = "That did not work: the person you transferred the caller to is on the call, " +
		"but your introduction was interrupted. Tell the caller, in your own words."

	coldTransfer = `{"destination":"Support"}`

	supportNumber         = "+15550002222"
	billingNumber         = "+15550003333"
	warmTransferToBilling = `{"destination":"Billing","summary":"` + aliceSummary + `"}`
)

var (
	alice = stt.Participant{ID: "alice"}
	human = stt.Participant{ID: "human"}
)

// ringsWarm has alice ask for a person. The model answers with a transfer, and ringsWarm returns
// once Sales is ringing.
func (s *AgentSuite) ringsWarm(arguments string) {
	s.onACall()
	s.offerDestinations(
		Destination{Name: "Sales", Number: salesNumber, Warm: true},
		Destination{Name: "Support", Number: supportNumber},
		Destination{Name: "Billing", Number: billingNumber, Warm: true},
	)
	s.join(true)
	s.model.reply = []string{"One moment."}
	s.model.then = []string{"I am still here."}
	s.asksFor("transfer", arguments)
	s.speak(alice)
	s.says(alice, "I want a person")
	s.eventually(func() bool { return len(s.line.handedOver()) == 1 }, "nobody was dialled")
}

// isAnsweredWhileItRings has alice speak while Sales is ringing, and waits for the answer to her.
func (s *AgentSuite) isAnsweredWhileItRings() {
	s.says(alice, "hello? are you there?")
	s.eventually(func() bool { return s.spokenText("I am still here.") }, "the caller was not answered")
}

// keepsTransferring has alice ask for a person once, and the model answer everything with a
// warm transfer.
func (s *AgentSuite) keepsTransferring() {
	s.onACall()
	s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: true})
	s.join(true)
	s.model.reply = []string{"I will try them."}
	s.model.then = []string{"I am still here."}
	s.model.keepCalling = true
	s.asksFor("transfer", warmTransfer)
	s.speak(alice)
	s.says(alice, "I want a person")
}

func resultsOf(events []Event) []string {
	var results []string
	for _, ran := range toolsRanIn(events) {
		results = append(results, ran.Result)
	}
	return results
}

// callsNext makes the model call the transfer tool in its next reply.
func (s *AgentSuite) callsNext(id, arguments string) {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.callsOn = len(s.model.asked) + 1
	s.model.calls = []llm.ToolCall{{ID: id, Name: "transfer", Arguments: arguments}}
}

func (s *AgentSuite) inHistory(text string) bool {
	return slices.ContainsFunc(s.history(), func(m llm.Message) bool { return strings.Contains(m.Content, text) })
}

func (s *AgentSuite) TestAWarmTransferNobodyAnswersKeepsTheAgentOnTheCall() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		dialled := time.Now()

		s.eventuallyWithin(func() bool { return len(toolsRanIn(s.reported())) == 1 }, 2*time.Minute, 100*time.Millisecond,
			"the transfer never gave up")
		gaveUp := time.Since(dialled)

		s.Equal(nobodyAnswered, toolsRanIn(s.reported())[0].Result)
		s.True(s.inHistory(nobodyAnswered), "the model was not told that nobody answered")
		s.eventually(func() bool { return s.spokenText("I am still here.") }, "the caller was left in silence")
		s.never(s.left, "the agent left the caller alone")
		s.Empty(transferredIn(s.reported()), "a transfer nobody answered was reported")
		s.False(s.spokenText("Alice needs a refund"), "the summary was said to nobody")
		s.Equal([]string{"leg-1"}, s.line.hungUp())

		s.Require().Len(s.line.rang(), 1)
		ring := s.line.rang()[0]
		s.Positive(ring, "the phone was left to ring for as long as the vendor likes")
		// Twilio can ring five seconds longer than it is asked to.
		s.Less(ring+5*time.Second, gaveUp, "somebody could answer after the agent gave up")
	})
}

func (s *AgentSuite) TestAWarmTransferNobodyAnsweredCanBeTriedAgain() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.nobodyAnswers()
		s.Empty(s.asksAgain("call-2", warmTransfer))

		s.speak(human)

		s.eventually(func() bool { return s.spokenText(aliceSummary) }, "the human was never introduced")
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]Transferred{{TurnID: "call-2", To: salesNumber, Summary: aliceSummary}},
			transferredIn(s.reported()))
		s.Equal([]string{"leg-1"}, s.line.hungUp(), "the person who answered the second try is on the call")
	})
}

func (s *AgentSuite) TestACallerIsToldWhenTheSecondTryIsNotAnsweredEither() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.nobodyAnswers()
		s.model.mu.Lock()
		s.model.replyOn = map[int][]string{3: {"I will try them again."}, 4: {"They are still not answering."}}
		s.model.mu.Unlock()
		s.Empty(s.asksAgain("call-2", warmTransfer))

		time.Sleep(arrivalTimeout)

		s.eventually(func() bool { return s.spokenText("They are still not answering.") }, "the caller was left in silence")
		s.Equal([]string{"leg-1", "leg-2"}, s.line.hungUp())
		s.False(s.left(), "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestATransferThatCouldNotBeDialledCanBeTriedAgain() {
	for name, warm := range map[string]bool{"warm": true, "cold": false} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.onACall()
				s.line.transferErr = fmt.Errorf("the trunk is down")
				s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: warm})
				s.join(true)
				s.model.reply = []string{"One moment."}
				s.model.then = []string{"That line is down."}
				s.asksFor("transfer", warmTransfer)
				s.speak(alice)
				s.says(alice, "I want a person")
				s.eventually(func() bool { return s.spokenText("That line is down.") }, "the caller was not told")
				s.line.fails(nil)
				s.callsNext("call-2", warmTransfer)

				s.says(alice, "please try again")

				s.eventually(func() bool { return len(s.line.handedOver()) == 1 }, "the transfer was not dialled again")
			})
		})
	}
}

func (s *AgentSuite) TestACallerWhoSpeaksWhileAWarmTransferRingsIsAnsweredAndTheTransferGoesOn() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(5 * time.Second)

		s.isAnsweredWhileItRings()
		s.True(s.inHistory(stillRunning), "the model was not told that the transfer is still running")
		s.never(s.left, "the agent left the caller alone")
		s.Empty(transferredIn(s.reported()), "nobody is on the call yet")

		s.speak(human)

		s.eventually(func() bool { return s.spokenText(aliceSummary) }, "the human was never introduced")
		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Len(transferredIn(s.reported()), 1)
		s.Len(s.line.attempted(), 1)
	})
}

func (s *AgentSuite) TestACallerWhoSpokeWhileAWarmTransferRangIsToldLaterThatNobodyAnswered() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(5 * time.Second)
		s.isAnsweredWhileItRings()
		s.model.mu.Lock()
		s.model.then = []string{"Nobody picked up."}
		s.model.mu.Unlock()

		time.Sleep(arrivalTimeout)

		s.eventually(func() bool { return s.spokenText("Nobody picked up.") }, "the caller was never told")
		s.True(s.inHistory(fmt.Sprintf(lateResult, "transfer", "call-1")+"\n"+nobodyAnswered), "the model was not told the result")
		s.Empty(unanswered(s.history()))
		s.False(s.left(), "the agent left the caller alone")
		s.Empty(transferredIn(s.reported()))
	})
}

func (s *AgentSuite) TestASecondTransferWhileAWarmOneRingsIsRefused() {
	for name, arguments := range map[string]string{"warm": warmTransfer, "cold": coldTransfer} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.ringsWarm(warmTransfer)
				s.callsNext("call-2", arguments)

				s.says(alice, "hurry up please")

				ran := s.awaitToolRan()
				s.Equal("call-2", ran.ID)
				s.Equal(anotherInProgress, ran.Result)
				s.Equal([]string{salesNumber}, s.line.attempted())
				s.speak(human)
				s.eventually(func() bool { return s.spokenText(aliceSummary) },
					"the refused transfer ended the one that rings")
			})
		})
	}
}

func (s *AgentSuite) TestAWarmTransferBesideAnotherCallInTheSameReplyStillHandsOver() {
	for name, beside := range map[string]llm.ToolCall{
		"a second transfer":              {ID: "call-2", Name: "transfer", Arguments: warmTransfer},
		"a second transfer, id reused":   {ID: "call-1", Name: "transfer", Arguments: warmTransfer},
		"another tool that owes a reply": {ID: "call-2", Name: "press_keypad", Arguments: `{"digits":""}`},
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.onACall()
				s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: true})
				s.join(true)
				s.model.reply = []string{"One moment."}
				s.asksFor("transfer", warmTransfer)
				s.model.calls = append(s.model.calls, beside)
				s.speak(alice)
				s.says(alice, "I want a person")
				s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 1 }, "the other call was not answered")
				// A person who is there before the dial is not the one who answers it.
				s.eventually(func() bool { return len(s.line.attempted()) == 1 }, "nobody was dialled")

				s.speak(human)

				s.eventually(func() bool { return s.spokenText(aliceSummary) }, "the human was never introduced")
				s.eventually(s.left, "the agent stayed on a call it had handed over")
				s.Equal([]string{salesNumber}, s.line.attempted())
			})
		})
	}
}

// Busy skips an owed reply only if it waits for the transfer. With no tool call pending, it does not.
func (s *AgentSuite) TestAReplyOwedWhileAWarmTransferRingsKeepsTheAgentBusy() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.agent.mu.Lock()
		s.agent.toolReply, s.agent.pendingTools = true, 0
		s.agent.mu.Unlock()

		s.True(s.agent.Busy())
	})
}

func (s *AgentSuite) TestAWarmTransferRingingAsTheAgentClosesIsNoTransfer() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)

		s.Require().NoError(s.agent.Close())

		s.Empty(transferredIn(s.reported()), "nobody was on the call to transfer to")
		s.Empty(toolsRanIn(s.reported()))
		s.False(s.inHistory(leftTheCall), "the conversation says the caller was transferred")
		s.Equal([]string{"leg-1"}, s.line.hungUp())
	})
}

func (s *AgentSuite) TestAnInterruptFromTheAPIDropsAWarmTransferAndKeepsTheAgent() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)

		s.agent.Interrupt()

		result := s.awaitToolRan().Result
		s.NotContains(result, leftTheCall)
		s.NotContains(result, "nobody answered", "the phone was still ringing")
		s.Equal([]string{"leg-1"}, s.line.hungUp())
		s.never(s.left, "the agent left the caller alone")
		s.Empty(transferredIn(s.reported()))
	})
}

// asksAgain has alice ask for a person again. It returns why the model's transfer was refused, and
// nothing if it was dialled.
func (s *AgentSuite) asksAgain(id, arguments string) string {
	dialled := len(s.line.attempted())
	s.callsNext(id, arguments)
	s.says(alice, "please try again, "+id)
	var refusal string
	s.eventually(func() bool {
		if len(s.line.attempted()) > dialled {
			return true
		}
		for _, ran := range toolsRanIn(s.reported()) {
			if ran.ID == id {
				refusal = ran.Result
			}
		}
		if len(s.line.attempted()) > dialled {
			// A dial that fails has a result too, and it can come between the two checks.
			refusal = ""
			return true
		}
		return refusal != ""
	}, "the model's transfer came to nothing")
	return refusal
}

// nobodyAnswers waits until the transfer that rings has gone unanswered and the caller was told.
func (s *AgentSuite) nobodyAnswers() {
	replies, ran := len(s.model.requests()), len(toolsRanIn(s.reported()))
	time.Sleep(arrivalTimeout)
	s.eventually(func() bool {
		return len(s.model.requests()) > replies && len(toolsRanIn(s.reported())) > ran && !s.agent.Busy()
	}, "the caller was never told")
}

func (s *AgentSuite) TestAWarmTransferNobodyAnsweredIsNotTriedAgainUntilTheCallerSpeaks() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.isAnsweredWhileItRings()
		s.callsNext("call-2", warmTransfer)
		time.Sleep(arrivalTimeout)

		s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 2 }, "the model made no second transfer")
		s.Equal(callerNotAsked, toolsRanIn(s.reported())[1].Result)
		s.Len(s.line.attempted(), 1)
		s.eventually(func() bool { return len(s.model.requests()) == 4 }, "the caller was not told of the refusal")

		s.Empty(s.asksAgain("call-3", warmTransfer))
	})
}

// inAToolsReply has the model look something up for alice and then make a transfer in its reply to
// the lookup. It returns what the transfer came to once the caller was told.
func (s *AgentSuite) inAToolsReply(arguments string) string {
	s.model.mu.Lock()
	asked := len(s.model.asked)
	s.model.takes = time.Second
	s.model.then = []string{"There is no person to talk to yet."}
	s.model.replyOn = map[int][]string{asked + 1: {}, asked + 2: {}}
	s.model.callsOn = asked + 1
	s.model.calls = []llm.ToolCall{{ID: "lookup", Name: "track_parcel", Arguments: `{}`}}
	s.model.mu.Unlock()
	ran := len(toolsRanIn(s.reported()))
	s.says(alice, "where is my parcel, and get me a person")
	s.eventually(func() bool { return len(toolsRanIn(s.reported())) == ran+1 }, "the lookup never ran")
	s.callsNext("in-reply", arguments)
	s.model.mu.Lock()
	s.model.callsOn = asked + 2
	s.model.mu.Unlock()

	s.eventuallyWithin(func() bool { return s.spokenText("There is no person to talk to yet.") }, 2*arrivalTimeout, 50*time.Millisecond,
		"the caller was left in silence")
	results := resultsOf(s.reported())
	s.Require().Len(results, ran+2)
	return results[ran+1]
}

func (s *AgentSuite) TestATransferRefusedInAReplyToAToolIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)

		s.Equal(anotherInProgress, s.inAToolsReply(coldTransfer))
		s.Equal([]string{salesNumber}, s.line.attempted())
	})
}

func (s *AgentSuite) TestATransferMadeInAReplyToAToolThatNobodyAnswersIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.nobodyAnswers()

		s.Equal(nobodyAnswered, s.inAToolsReply(warmTransfer))
	})
}

func (s *AgentSuite) TestATransferRefusedInAReplyToAToolAfterAnInterruptIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.agent.Interrupt()
		s.awaitToolRan()

		s.Equal(stillRinging, s.inAToolsReply(warmTransfer))
	})
}

func (s *AgentSuite) TestATransferPastTheLimitInAReplyToAToolIsToldToTheCaller() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.nobodyAnswers()
		s.Empty(s.asksAgain("call-2", warmTransfer))
		s.nobodyAnswers()
		s.Empty(s.asksAgain("call-3", warmTransfer))
		s.nobodyAnswers()

		s.Equal(tooManyUnfinished, s.inAToolsReply(warmTransfer))
	})
}

func (s *AgentSuite) TestAColdTransferNeedsNoWordFromTheCallerAfterAnUnansweredOne() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.callsNext("call-2", coldTransfer)

		time.Sleep(arrivalTimeout)

		s.eventually(s.left, "the agent did not hand over to the second person")
		s.Equal([]string{salesNumber, supportNumber}, s.line.attempted())
	})
}

func (s *AgentSuite) TestAModelThatKeepsTransferringDialsOnceWhileTheCallerIsSilent() {
	for name, row := range map[string]struct{ limit, requests int }{
		"default tool rounds":            {0, 9},
		"no limit on tool rounds":        {-1, 9},
		"a limit below the default":      {3, 4},
		"a limit just below the default": {7, 8},
		"a limit above the default":      {12, 9},
	} {
		s.Run(name, func() {
			s.toolRoundLimit = row.limit
			s.onFakeClock(func() {
				s.keepsTransferring()
				s.model.mu.Lock()
				// The model takes time to answer, and stops after 30 requests if nothing else stops it.
				s.model.takes, s.model.callsUntil = time.Second, 30
				s.model.mu.Unlock()

				time.Sleep(20 * time.Minute)

				s.Len(s.line.attempted(), 1)
				s.False(s.left(), "the agent left the caller alone")
				s.True(s.spokenText("I am still here."), "the caller was left in silence")
				s.False(s.agent.Busy(), "the model never stopped")
				s.Len(s.model.requests(), row.requests)
			})
		})
	}
}

func (s *AgentSuite) TestARefusedTransferIsToldAgainOnceTheCallerSpeaks() {
	s.onFakeClock(func() {
		s.toolRoundLimit = -1
		s.keepsTransferring()
		s.model.mu.Lock()
		s.model.takes, s.model.callsUntil = time.Second, 60
		s.model.mu.Unlock()
		time.Sleep(5 * time.Minute)
		s.Len(s.model.requests(), 9)

		s.says(alice, "please try again")
		time.Sleep(5 * time.Minute)

		s.Len(s.model.requests(), 18)
		s.Len(s.line.attempted(), 2)
	})
}

func (s *AgentSuite) TestALookupIsStillAnsweredWithoutEndWhenToolRoundsHaveNoLimit() {
	s.onFakeClock(func() {
		s.ownsTools("nothing found, look again")
		s.toolRoundLimit = -1
		s.join(true)
		s.model.reply = []string{"Looking."}
		s.model.keepCalling, s.model.callsUntil, s.model.takes = true, 30, time.Second
		s.asksFor("lookup_order", `{}`)
		s.speak(alice)
		s.says(alice, "find my order")

		time.Sleep(5 * time.Minute)

		s.Len(s.model.requests(), 30)
	})
}

func (s *AgentSuite) TestANativeModelThatKeepsTransferringIsMadeToAnswer() {
	for name, limit := range map[string]int{"a limit above the default": 12, "no limit on tool rounds": -1} {
		s.Run(name, func() {
			s.toolRoundLimit = limit
			s.onFakeClock(func() {
				model := s.ringsNative()
				model.calls.Lock()
				model.keepsAsking = true
				model.calls.Unlock()

				time.Sleep(10 * time.Minute)

				_, answers, _ := model.told()
				s.Len(answers, 8)
				s.Len(s.line.attempted(), 1)
				s.False(s.left(), "the agent left the caller alone")
			})
		})
	}
}

func (s *AgentSuite) TestTheTransfersThatReachNobodyAreCountedAcrossDestinations() {
	for name, limit := range map[string]int{"default tool rounds": 0, "no limit on tool rounds": -1} {
		s.Run(name, func() {
			s.toolRoundLimit = limit
			s.onFakeClock(func() {
				s.ringsWarm(warmTransfer)
				s.nobodyAnswers()
				s.Empty(s.asksAgain("call-2", warmTransferToBilling))
				s.nobodyAnswers()
				s.Empty(s.asksAgain("call-3", warmTransfer))
				s.nobodyAnswers()

				s.eventually(func() bool { return len(toolsRanIn(s.reported())) == 3 }, "the third transfer never gave up")
				s.Equal([]string{nobodyAnswered, nobodyAnswered, lastUnanswered}, resultsOf(s.reported()))
				s.Equal(tooManyUnfinished, s.asksAgain("call-4", warmTransferToBilling))

				s.Equal([]string{salesNumber, billingNumber, salesNumber}, s.line.attempted())
				s.Equal([]string{"leg-1", "leg-2", "leg-3"}, s.line.hungUp())
				s.Empty(s.asksAgain("call-5", coldTransfer), "a cold transfer has no limit")
			})
		})
	}
}

func (s *AgentSuite) TestAnInterruptedTransferCountsAsOneThatReachedNobody() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		for _, id := range []string{"call-2", "call-3"} {
			s.agent.Interrupt()
			time.Sleep(arrivalTimeout)
			s.Empty(s.asksAgain(id, warmTransfer))
		}
		s.agent.Interrupt()
		time.Sleep(arrivalTimeout)

		s.Equal(tooManyUnfinished, s.asksAgain("call-4", warmTransfer))
	})
}

func (s *AgentSuite) TestATransferThatFailsToDialDoesNotCountTowardsTheLimit() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.nobodyAnswers()
		s.line.fails(errors.New("the trunk is down"))
		for _, id := range []string{"call-2", "call-3", "call-4"} {
			s.Empty(s.asksAgain(id, warmTransfer))
		}
		s.line.fails(nil)

		s.Empty(s.asksAgain("call-5", warmTransfer))
	})
}

func (s *AgentSuite) TestANativeModelIsHeldToTheSameTransferLimits() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		time.Sleep(arrivalTimeout + time.Second)
		model.asks("call-2", "transfer", warmTransfer)
		time.Sleep(time.Second)
		s.Len(s.line.attempted(), 1, "the phone rang again before the caller spoke")

		for i := range 3 {
			model.hears(alice)
			model.asks(fmt.Sprintf("again-%d", i), "transfer", warmTransfer)
			time.Sleep(arrivalTimeout + time.Second)
		}

		_, answers, _ := model.told()
		s.Equal([]string{nobodyAnswered, callerNotAsked, nobodyAnswered, lastUnanswered, tooManyUnfinished}, answers)
		s.Len(s.line.attempted(), 3)
		s.False(s.left(), "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestNoTransferIsDialledWhileAnInterruptedOneMayStillRing() {
	for name, arguments := range map[string]string{"warm": warmTransfer, "cold": coldTransfer} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.ringsWarm(warmTransfer)
				dialled := time.Now()
				time.Sleep(20 * time.Second)
				s.agent.Interrupt()

				s.Equal(stillRinging, s.asksAgain("call-2", arguments))
				time.Sleep(time.Until(dialled.Add(44 * time.Second)))
				s.Equal(stillRinging, s.asksAgain("call-3", arguments))
				time.Sleep(time.Until(dialled.Add(46 * time.Second)))
				s.Empty(s.asksAgain("call-4", arguments))

				s.Len(s.line.attempted(), 2)
			})
		})
	}
}

func (s *AgentSuite) TestAnInterruptedDialMayStillRing() {
	s.onFakeClock(func() {
		s.onACall()
		dialling := make(chan struct{})
		s.line.dialling, s.line.transferErr = dialling, context.Canceled
		s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: true})
		s.join(true)
		s.model.reply = []string{"One moment."}
		s.asksFor("transfer", warmTransfer)
		s.speak(alice)
		s.says(alice, "I want a person")
		<-dialling

		s.agent.Interrupt()

		s.awaitToolRan()
		s.Equal(stillRinging, s.asksAgain("call-2", warmTransfer))
		s.Len(s.line.attempted(), 1)
	})
}

func (s *AgentSuite) TestAWarmTransferInterruptedBeforeItsDialDialsNobody() {
	s.onFakeClock(func() {
		s.onACall()
		s.offerDestinations(Destination{Name: "Sales", Number: salesNumber, Warm: true})
		s.join(true)
		s.model.reply = []string{"One moment."}
		s.speak(alice)
		interrupted, cancel := context.WithCancel(s.ctx)
		cancel()

		for range maxUnfinished {
			_, left, err := s.agent.transfer(interrupted, llm.ToolCall{ID: "call-1", Name: "transfer", Arguments: warmTransfer})
			s.ErrorIs(err, context.Canceled)
			s.False(left)
		}

		s.Empty(s.line.attempted())
		s.Empty(s.asksAgain("call-2", warmTransfer), "a transfer that rang nobody holds up the next one")
	})
}

func (s *AgentSuite) TestAColdTransferInterruptedBeforeItsDialIsStillHandedToTheLine() {
	s.onFakeClock(func() {
		s.onACall()
		s.offerDestinations(Destination{Name: "Support", Number: supportNumber})
		s.join(true)
		interrupted, cancel := context.WithCancel(s.ctx)
		cancel()

		// Only the hand-off is the agent's: what a cancelled context does to the dial is the line's.
		_, _, _ = s.agent.transfer(interrupted, llm.ToolCall{ID: "call-1", Name: "transfer", Arguments: coldTransfer})

		s.Equal([]string{supportNumber}, s.line.attempted())
	})
}

func (s *AgentSuite) TestAColdTransferInterruptedAsItIsDialledStillHandsOver() {
	s.onFakeClock(func() {
		s.onACall()
		dialling := make(chan struct{})
		s.line.dialling = dialling
		s.offerDestinations(Destination{Name: "Support", Number: supportNumber})
		s.join(true)
		s.model.reply = []string{"One moment."}
		s.asksFor("transfer", coldTransfer)
		s.speak(alice)
		s.says(alice, "I want a person")
		<-dialling

		s.agent.Interrupt()

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Len(transferredIn(s.reported()), 1)
		s.Empty(s.line.hungUp(), "the person still has to answer")
	})
}

// arrivesAfterTheLastCheck has a person speak after the only check of a wait. It returns whether
// the wait, ended by its own limit or by ctx, found them.
func (s *AgentSuite) arrivesAfterTheLastCheck(ctx context.Context) bool {
	s.join(true)
	s.speak(alice)
	s.eventually(func() bool { return s.listening(alice.ID) }, "the caller was never heard")
	known := s.agent.heardSoFar()
	time.AfterFunc(arrivalPoll+arrivalPoll/4, func() { s.speak(human) })
	began := time.Now()
	arrived := s.agent.awaitArrival(ctx, known, arrivalPoll+arrivalPoll/2)
	s.Less(time.Since(began), 2*arrivalPoll, "the wait went on to a second check")
	return len(arrived) > 0
}

func (s *AgentSuite) TestAPersonHeardAfterTheLastCheckHasArrived() {
	s.onFakeClock(func() {
		s.True(s.arrivesAfterTheLastCheck(s.ctx))
	})
}

func (s *AgentSuite) TestAPersonHeardAsTheWaitIsInterruptedHasNotArrived() {
	s.onFakeClock(func() {
		ctx, cancel := context.WithTimeout(s.ctx, arrivalPoll+arrivalPoll/3)
		defer cancel()

		s.False(s.arrivesAfterTheLastCheck(ctx))
	})
}

// interruptsAsThePersonArrives has the API interrupt a transfer after the person has made a sound and before the
// transfer has found them.
func (s *AgentSuite) interruptsAsThePersonArrives() {
	s.ringsWarm(warmTransfer)
	time.Sleep(5*time.Second + arrivalPoll/2)
	s.speak(human)
	s.eventually(func() bool { return s.listening(human.ID) }, "the human was never heard")

	s.agent.Interrupt()

	s.awaitToolRan()
	s.Empty(transferredIn(s.reported()), "the interrupt came too late for this test")
}

func (s *AgentSuite) TestTheNextWordsAfterAnInterruptAsThePersonArrivesAreAnswered() {
	for name, speaker := range map[string]stt.Participant{"the caller": alice, "the person": human} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.interruptsAsThePersonArrives()

				s.says(speaker, "hello? is anybody there?")

				s.eventually(func() bool { return s.spokenText("I am still here.") }, "nobody was answered")
				s.False(s.left())
			})
		})
	}
}

func (s *AgentSuite) TestAnInterruptAsThePersonArrivesHoldsUpNoOtherTransfer() {
	s.onFakeClock(func() {
		s.interruptsAsThePersonArrives()

		s.Empty(s.line.hungUp(), "the person is on the call")
		s.Empty(s.asksAgain("call-2", warmTransfer))
	})
}

func (s *AgentSuite) TestAReplyOwedAfterAnInterruptedTransferKeepsTheAgentBusy() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.agent.Interrupt()
		s.awaitToolRan()
		s.agent.mu.Lock()
		s.agent.toolReply, s.agent.pendingTools = true, 1
		s.agent.mu.Unlock()

		s.True(s.agent.Busy(), "a reply owed to another tool was not counted")
	})
}

func (s *AgentSuite) TestAWarmTransferWithNoSummaryLeavesOnlyOnceThePersonIsOn() {
	s.onFakeClock(func() {
		s.ringsWarm(`{"destination":"Sales"}`)
		time.Sleep(10 * time.Second)
		s.False(s.left(), "the agent left before anybody answered")
		s.Empty(transferredIn(s.reported()))
		said := len(s.voice.spoken())

		s.speak(human)

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]Transferred{{TurnID: "call-1", To: salesNumber}}, transferredIn(s.reported()))
		s.Len(s.voice.spoken(), said, "there was no summary to say")
	})
}

func (s *AgentSuite) TestAnInterruptDuringTheSummaryKeepsTheAgentOnTheCall() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.startsTheSummary()

		s.agent.Interrupt()

		s.eventually(func() bool { return s.spokenText("I am still here.") }, "the caller was not answered")
		s.edge.holdSpeech(false)
		s.never(s.left, "the agent left while the caller talked to it")
		s.Empty(s.line.hungUp(), "the person is on the call")
	})
}

// startsTheSummary has the person answer, and returns while the summary is still being heard.
func (s *AgentSuite) startsTheSummary() {
	s.edge.holdSpeech(true)
	s.speak(human)
	s.eventually(func() bool { return s.spokenText(aliceSummary) }, "the human was never introduced")
}

// wasToldOnce checks that the history says once that the introduction was interrupted.
func (s *AgentSuite) wasToldOnce() {
	told := 0
	for _, m := range s.history() {
		if strings.HasSuffix(m.Content, introductionCut) {
			told++
		}
		s.NotContains(m.Content, salesNumber)
	}
	s.Equal(1, told, "the model was not told once that the person is on the call")
}

func (s *AgentSuite) TestAModelLearnsOnceThatThePersonIsOnWhenTheSummaryIsCut() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.startsTheSummary()

		s.agent.Interrupt()

		s.awaitToolRan()
		time.Sleep(time.Minute)
		s.wasToldOnce()
		s.Empty(unanswered(s.history()))
		s.Len(s.model.requests(), 2, "the interruption earned more than its own reply")
	})
}

func (s *AgentSuite) TestAModelToldTheTransferStillRunsLearnsThatThePersonIsOnWhenTheSummaryIsCut() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		time.Sleep(5 * time.Second)
		s.isAnsweredWhileItRings()
		s.startsTheSummary()

		s.agent.Interrupt()

		s.awaitToolRan()
		time.Sleep(time.Minute)
		s.True(s.inHistory(fmt.Sprintf(lateResult, "transfer", "call-1")+"\n"+introductionCut), "the model still believes the phone rings")
		s.wasToldOnce()
		s.Empty(unanswered(s.history()))
		s.Len(s.model.requests(), 3, "the interruption did not earn one reply")
		s.False(s.left(), "the agent left after an introduction that was cut")
	})
}

func (s *AgentSuite) TestATransferInterruptedBeforeAnybodyAnswersSaysNothingOfAPerson() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.isAnsweredWhileItRings()
		before := s.history()

		s.agent.Interrupt()

		s.awaitToolRan()
		time.Sleep(time.Minute)
		s.Equal(before, s.history())
	})
}

func (s *AgentSuite) TestAnAgentClosedWhileItIntroducesAddsNoResult() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		s.isAnsweredWhileItRings()
		s.startsTheSummary()

		s.Require().NoError(s.agent.Close())

		s.False(s.inHistory(introductionCut))
		s.False(s.inHistory(fmt.Sprintf(lateResult, "transfer", "call-1")))
	})
}

func (s *AgentSuite) TestANativeHistorySaysThePersonIsOnWhenTheIntroductionIsCut() {
	for name, spoke := range map[string]bool{"the caller spoke during the ring": true, "nobody spoke during the ring": false} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				model := s.ringsNative()
				if spoke {
					model.takesBack("call-1")
					time.Sleep(time.Second)
				}
				s.speak(human)
				s.eventually(func() bool { prompts, _, _ := model.told(); return len(prompts) == 1 }, "the human was never introduced")

				s.agent.Interrupt()

				s.awaitToolRan()
				time.Sleep(time.Minute)
				s.wasToldOnce()
				prompts, answers, refusals := model.told()
				if spoke {
					s.Equal([]string{fmt.Sprintf(lateResult, "transfer", "call-1") + "\n" + introductionCut}, prompts[1:])
					s.Empty(answers)
				} else {
					s.Len(prompts, 1)
					s.Equal([]string{introductionCut}, answers)
				}
				s.Zero(refusals)
			})
		})
	}
}

// The interrupt comes before the first word of the summary is spoken, so the agent is quiet at once.
func (s *AgentSuite) TestASummaryInterruptedBeforeItIsSpokenKeepsTheAgentOnTheCall() {
	s.onFakeClock(func() {
		s.ringsWarm(warmTransfer)
		synthesizing, release := make(chan struct{}), make(chan struct{})
		s.voice.mu.Lock()
		s.voice.refuses = ttsrouter.ErrInterrupted
		s.voice.synthesizing, s.voice.synthesisRelease = synthesizing, release
		s.voice.mu.Unlock()
		s.speak(human)
		<-synthesizing

		s.agent.Interrupt()
		close(release)

		s.awaitToolRan()
		s.never(s.left, "the agent left a caller who talked over the summary")
	})
}

func (s *AgentSuite) TestAColdTransferRingsForAsLongAsTheVendorLikes() {
	s.onFakeClock(func() {
		s.ringsWarm(`{"destination":"Support","summary":"` + aliceSummary + `"}`)

		s.eventually(s.left, "the agent waited for somebody to answer a cold transfer")
		s.Equal([]time.Duration{0}, s.line.rang())
		s.Equal([]Transferred{{TurnID: "call-1", To: supportNumber}}, transferredIn(s.reported()))
	})
}

// takingBackSTS is a fake speech-to-speech model. Like Gemini, it cancels its tool calls when the
// caller speaks, and then refuses an answer to them.
type takingBackSTS struct {
	*stubSTS

	calls    sync.Mutex
	open     map[string]bool
	prompts  []string
	answers  []string
	refusals int
	// promptErr, if set, is what a prompt fails with.
	promptErr error
	// keepsAsking makes the model answer each result with a new transfer, unless it is asked to
	// call no tool.
	keepsAsking bool
	// next is the session opened once this one is lost.
	next *takingBackSTS
	// refused is how many times a new session is refused first.
	refused atomic.Int32
}

func newTakingBackSTS() *takingBackSTS {
	return &takingBackSTS{stubSTS: newStubSTS(""), open: map[string]bool{}}
}

// registry offers the model as OpenAI's.
func (s *takingBackSTS) registry() *stsrouter.Registry {
	registry := stsrouter.NewRegistry()
	registry.Register("openai", func(routing.Spec) (sts.STS, error) {
		if s.refused.Add(-1) >= 0 {
			return nil, errors.New("connection refused")
		}
		return cmp.Or(s.next, s), nil
	}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	return registry
}

// loses breaks the model's session, and returns the one that takes its place.
func (s *takingBackSTS) loses() *takingBackSTS {
	s.next = newTakingBackSTS()
	s.emitter.Send(sts.Error{Err: errors.New("connection reset"), Fatal: true})
	_ = s.Close()
	return s.next
}

func (s *takingBackSTS) asks(id, name, arguments string) {
	s.calls.Lock()
	s.open[id] = true
	s.calls.Unlock()
	s.emitter.Send(sts.ToolCall{ResponseID: "r1", CallID: id, Name: name, Arguments: arguments})
}

// hears has the model report a turn of the participant's and answer it.
func (s *takingBackSTS) hears(participant stt.Participant) {
	s.emitter.Send(sts.SpeechStarted{Participant: participant, At: time.Now()})
	s.emitter.Send(sts.SpeechStopped{Participant: participant, At: time.Now()})
	s.replies()
}

func (s *takingBackSTS) replies() {
	s.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2})
	s.emitter.Send(sts.ResponseComplete{ResponseID: "r2", Generation: 2})
}

func (s *takingBackSTS) takesBack(id string) {
	s.calls.Lock()
	delete(s.open, id)
	s.calls.Unlock()
	s.emitter.Send(sts.ToolCancel{CallIDs: []string{id}})
}

func (s *takingBackSTS) Answer(id, output string, _ error) error {
	s.calls.Lock()
	defer s.calls.Unlock()
	if !s.open[id] {
		s.refusals++
		return fmt.Errorf("no tool call %q is waiting for an answer", id)
	}
	delete(s.open, id)
	s.answers = append(s.answers, output)
	if s.keepsAsking {
		id = fmt.Sprintf("again-%d", len(s.answers))
		time.AfterFunc(time.Second, func() { s.asks(id, "transfer", warmTransfer) })
	}
	return nil
}

func (s *takingBackSTS) AnswersWithoutTools() bool {
	s.calls.Lock()
	defer s.calls.Unlock()
	return s.keepsAsking
}

func (s *takingBackSTS) AnswerWithoutTools(id, output string, err error) error {
	s.calls.Lock()
	s.keepsAsking = false
	s.calls.Unlock()
	return s.Answer(id, output, err)
}

func (s *takingBackSTS) Prompt(text string) error {
	s.calls.Lock()
	defer s.calls.Unlock()
	if s.promptErr != nil {
		return s.promptErr
	}
	s.prompts = append(s.prompts, text)
	return nil
}

func (s *takingBackSTS) told() (prompts, answers []string, refusals int) {
	s.calls.Lock()
	defer s.calls.Unlock()
	return slices.Clone(s.prompts), slices.Clone(s.answers), s.refusals
}

// ringsNative has a native agent's model make a warm transfer, and returns once it rings.
func (s *AgentSuite) ringsNative() *takingBackSTS {
	s.onACall()
	model := newTakingBackSTS()
	destinations := []Destination{{Name: "Sales", Number: salesNumber, Warm: true}}
	s.joinNative(model.registry(), Options{
		CustomerID: "acme", STSTarget: "openai/gpt-realtime-2", Telephony: s.line, Destinations: destinations,
		MaxToolRounds: s.toolRoundLimit,
		Tools:         harness.Tools{Tools: []harness.Tool{DestinationTransfer(destinations)}},
	})
	s.speak(alice)
	s.eventually(func() bool {
		_, heard := s.agent.heardSoFar()[alice.ID]
		return heard
	}, "the caller was never heard")
	model.asks("call-1", "transfer", warmTransfer)
	s.eventually(func() bool { return len(s.line.handedOver()) == 1 }, "nobody was dialled")
	return model
}

func (s *AgentSuite) TestANativeModelIsToldThatNobodyAnswered() {
	s.onFakeClock(func() {
		model := s.ringsNative()

		time.Sleep(arrivalTimeout + time.Second)

		_, answers, _ := model.told()
		s.Equal([]string{nobodyAnswered}, answers)
		s.False(s.left(), "the agent left the caller alone")
		s.Empty(transferredIn(s.reported()))
	})
}

func (s *AgentSuite) TestANativeModelThatTookTheTransferBackIsToldLaterThatNobodyAnswered() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(5 * time.Second)
		s.False(s.left(), "the caller spoke and the agent left them alone")

		s.edge.holdSpeech(true)
		time.Sleep(arrivalTimeout)
		prompts, _, _ := model.told()
		s.Empty(prompts, "the result was prompted while the agent was still heard")
		s.edge.holdSpeech(false)
		time.Sleep(time.Second)

		prompts, answers, refusals := model.told()
		s.Equal([]string{fmt.Sprintf(lateResult, "transfer", "call-1") + "\n" + nobodyAnswered}, prompts)
		s.Empty(answers)
		s.Zero(refusals, "the model was answered a call it had taken back")
		s.False(s.left(), "the agent left the caller alone")
	})
}

func (s *AgentSuite) TestANativeModelIsNotToldTheResultWhileTheCallerTalksOrWaits() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(arrivalTimeout - time.Second)
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		time.Sleep(5 * time.Second)
		prompts, _, _ := model.told()
		s.Empty(prompts, "the model was made to speak over the caller")

		model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		time.Sleep(time.Second)
		prompts, _, _ = model.told()
		s.Empty(prompts, "the result was prompted before the caller was answered")
		model.replies()
		time.Sleep(time.Second)

		prompts, _, _ = model.told()
		s.Len(prompts, 1, "the model was never told that nobody answered")
	})
}

func (s *AgentSuite) TestANativeModelIsNotToldTheResultBeforeItAnswersACallerWhoTalkedOverIt() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(arrivalTimeout - time.Second)
		model.emitter.Send(sts.ResponseStarted{ResponseID: "r3", Generation: 3})
		time.Sleep(5 * time.Second)
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		model.emitter.Send(sts.ResponseComplete{ResponseID: "r3", Generation: 3})
		time.Sleep(time.Second)
		prompts, _, _ := model.told()
		s.Empty(prompts, "the result was prompted before the caller was answered")

		model.replies()
		time.Sleep(time.Second)

		prompts, _, _ = model.told()
		s.Len(prompts, 1, "the model was never told that nobody answered")
	})
}

func (s *AgentSuite) TestFinishedWorkIsNotToldToANativeCallerWhoTalksOrWaits() {
	s.onFakeClock(func() {
		s.subagent = newStubLLM()
		models := llmrouter.NewRegistry()
		models.Register("stub", func(routing.Spec) (llmrouter.Provider, error) { return s.subagent, nil })
		reasoner, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: models})
		s.Require().NoError(err)
		s.T().Cleanup(reasoner.Close)
		model := newTakingBackSTS()
		s.joinNative(model.registry(), Options{
			CustomerID: "acme", STSTarget: "openai/gpt-realtime-2", LLM: reasoner, SubagentTarget: "stub/stub-model",
			Skills: harness.Skills{Skills: []harness.Skill{{Name: "think", Description: "reason", Instructions: "Solve it", Deadline: time.Minute}}},
		})
		model.asks("call-1", "delegate_skill", `{"skill":"think","prompt":"Work out the booking total"}`)
		s.eventually(func() bool { return len(s.subagent.requests()) == 1 }, "the work never started")
		time.Sleep(time.Second)
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		request := s.subagent.requests()[0]
		s.subagent.writes(request.ID, "The total is 42 dollars.")
		s.subagent.finishes(request.ID)
		time.Sleep(5 * time.Second)
		prompts, _, _ := model.told()
		s.Empty(prompts, "the model was made to speak over the caller")

		// Between two ticks, so none falls in the moment the stop is taken in.
		time.Sleep(presenceTick / 2)
		model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		time.Sleep(time.Second)
		prompts, _, _ = model.told()
		s.Empty(prompts, "the model was prompted before it answered the caller")

		model.replies()
		time.Sleep(time.Second)
		prompts, _, _ = model.told()
		s.Require().Len(prompts, 1, "the caller was never told about the work")
		s.Contains(prompts[0], "The total is 42 dollars.")
	})
}

func (s *AgentSuite) TestANativeToolUpdateWaitsWhileTheCallerTalksOrWaits() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		updates := func() int {
			time.Sleep(time.Second)
			s.agent.mu.Lock()
			defer s.agent.mu.Unlock()
			return len(s.agent.toolUpdates)
		}
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		s.Zero(updates())
		s.agent.mu.Lock()
		s.agent.toolUpdates = map[string]toolUpdate{"call-1": {text: "still ringing"}}
		s.agent.mu.Unlock()
		s.Equal(1, updates(), "the update was said over the caller")

		// Between two ticks, so none falls in the moment the stop is taken in.
		time.Sleep(presenceTick / 2)
		model.emitter.Send(sts.SpeechStopped{Participant: alice, At: time.Now()})
		s.Equal(1, updates(), "the update was said before the caller was answered")

		model.replies()
		s.Zero(updates(), "the update was never said")
	})
}

func (s *AgentSuite) TestANativeAgentClosedBeforeTheResultIsToldPromptsNothing() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(arrivalTimeout - time.Second)
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		time.Sleep(5 * time.Second)

		s.Require().NoError(s.agent.Close())

		prompts, _, _ := model.told()
		s.Empty(prompts)
		s.Zero(countOf[Error](s.reported()))
	})
}

// A lost session is reopened only once no call runs, so a result that waits must not count as one.
func (s *AgentSuite) TestANativeSessionLostBeforeTheResultIsToldIsReopenedAndTold() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(arrivalTimeout - time.Second)
		model.emitter.Send(sts.SpeechStarted{Participant: alice, At: time.Now()})
		time.Sleep(5 * time.Second)

		// The refusals leave a gap of more than arrivalPoll with no session to prompt.
		model.refused.Store(2)
		reopened := model.loses()
		time.Sleep(10 * time.Second)

		s.False(s.left(), "the agent left the caller alone")
		prompts, _, _ := reopened.told()
		s.Len(prompts, 1, "the model was never told that nobody answered")
		s.False(slices.ContainsFunc(s.reported(), func(event Event) bool {
			failure, failed := event.(Error)
			return failed && failure.Context == "sts"
		}), "the result was sent to the lost session")
	})
}

func (s *AgentSuite) TestALateResultTheModelRefusesIsReported() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(time.Second)
		model.calls.Lock()
		model.promptErr = errors.New("the socket is gone")
		model.calls.Unlock()

		time.Sleep(arrivalTimeout)

		failure, reported := firstOf[Error](s.reported())
		s.Require().True(reported, "a result the model never got was not reported")
		s.Equal("sts", failure.Context)
	})
}

func (s *AgentSuite) TestATransferWithABlankSummaryIsCold() {
	s.onFakeClock(func() {
		s.onACall()
		s.join(true)
		s.agent.prompt = "Hand callers who want a person to " + salesNumber + "."
		s.model.reply = []string{"One moment."}
		s.asksFor("transfer", `{"to":"`+salesNumber+`","summary":"  "}`)
		s.speak(alice)
		s.says(alice, "I want a person")

		s.eventually(s.left, "the agent waited for somebody to answer a cold transfer")
		s.Equal([]time.Duration{0}, s.line.rang())
	})
}

func (s *AgentSuite) TestANativeModelThatTookTheTransferBackStillIntroducesThePerson() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(5 * time.Second)

		s.speak(human)
		time.Sleep(greetingDue + time.Second)
		model.replies()

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		prompts, _, refusals := model.told()
		s.Require().Len(prompts, 1)
		s.Contains(prompts[0], aliceSummary)
		s.Zero(refusals, "the model was answered a call it had taken back")
		s.Len(transferredIn(s.reported()), 1)
	})
}

func (s *AgentSuite) TestANativeTransferDroppedAfterTheModelTookItBackIsNotReported() {
	s.onFakeClock(func() {
		model := s.ringsNative()
		model.takesBack("call-1")
		time.Sleep(time.Second)

		s.agent.Interrupt()

		s.awaitToolRan()
		time.Sleep(time.Second)
		prompts, answers, _ := model.told()
		s.Empty(prompts)
		s.Empty(answers)
		s.False(s.left(), "the agent left the caller alone")
	})
}
