package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

const (
	orderShips      = "order 12 ships tomorrow"
	parcelInUtrecht = "the parcel is in Utrecht"
)

var (
	quickLookup = llm.ToolCall{ID: "quick", Name: "lookup_order", Arguments: `{"order":"12"}`}
	slowParcel  = llm.ToolCall{ID: "slow", Name: "track_parcel", Arguments: `{}`}
	toSales     = llm.ToolCall{ID: "handover", Name: "transfer", Arguments: warmTransfer}
	sayBye      = llm.ToolCall{ID: "bye", Name: toolEndCall, Arguments: `{}`}
	toSupport   = llm.ToolCall{ID: "handover", Name: "transfer", Arguments: coldTransfer}
)

// asksForBoth has alice ask for two things, and the model answers with the words in said and both calls in one reply.
// The model returns its lines only after the quick call has a result, as on a real call.
func (s *AgentSuite) asksForBoth(said, lines []string, answer string, runner *stubToolRunner, calls ...llm.ToolCall) {
	s.onACall()
	s.runner = runner
	s.ender = &stubEnder{}
	s.tools.Tools = append(s.tools.Tools,
		harness.Tool{Name: "lookup_order", Description: "find an order by its number"},
		harness.Tool{Name: "track_parcel", Description: "track a parcel"})
	s.offerDestinations(
		Destination{Name: "Sales", Number: salesNumber, Warm: true},
		Destination{Name: "Support", Number: supportNumber},
	)
	s.join(true)
	written := make(chan struct{})
	s.model.holdCompose = written
	s.model.reply, s.model.then = said, []string{answer}
	s.model.composes = lines
	s.model.calls = calls
	s.speak(alice)
	s.says(alice, "where is my order, and I need something else too")
	s.eventually(func() bool { return len(toolsRanIn(s.reported())) > 0 }, "the quick call never came back")
	// The agent reports a tool result a moment before the agent handles the result, so the test waits first.
	time.Sleep(50 * time.Millisecond)
	close(written)
}

// quickAndSlow answers a quick call at once with quick, and the parcel call after wait with slow.
func quickAndSlow(quick, slow string, wait time.Duration) *stubToolRunner {
	return &stubToolRunner{run: func(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
		if call.Name != slowParcel.Name {
			return llm.TextParts(quick), nil
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
		return llm.TextParts(slow), nil
	}}
}

// heard returns what the voice was asked to say, in order.
func (s *AgentSuite) heard() []string {
	var said []string
	for _, request := range s.voice.spoken() {
		if request.Text != "" {
			said = append(said, request.Text)
		}
	}
	return said
}

// lastAsked returns the tool results that the model had when it wrote its last reply.
func (s *AgentSuite) lastAsked() []string {
	requests := s.model.requests()
	var results []string
	for _, message := range requests[len(requests)-1].Input {
		if message.Role == llm.ToolResult {
			// The agent appends a line on how to say a result, so keep only the first line.
			result, _, _ := strings.Cut(message.Content, "\n")
			results = append(results, result)
		}
	}
	return results
}

func (s *AgentSuite) TestACallerHearsThatAWarmTransferRingsAfterAQuickToolCameBack() {
	const answer = "Sales did not pick up and your order is on its way."
	lines := []string{"Let me find somebody in Sales.", "Their phone is still ringing.", "No answer so far."}
	for name, lookup := range map[string]struct {
		runner *stubToolRunner
		call   llm.ToolCall
		result string
	}{
		"it worked": {&stubToolRunner{result: orderShips}, quickLookup, orderShips},
		"it failed": {&stubToolRunner{err: errors.New("down")}, quickLookup,
			"That did not work: the tool failed. Tell the caller, in your own words."},
		"it was refused": {&stubToolRunner{}, llm.ToolCall{ID: "quick", Name: "search", Arguments: `{}`},
			"That did not work: search is not one of your tools. Use only the tools you were given. Tell the caller, in your own words."},
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.asksForBoth([]string{}, lines, answer, lookup.runner, lookup.call, toSales)

				s.nobodyAnswers()

				s.Equal(append(lines[:3:3], answer), s.heard())
				s.Equal([]string{lookup.result, nobodyAnswered}, s.lastAsked())
				s.Len(s.model.requests(), 2, "both results get one reply")
				s.Empty(unanswered(s.history()))
			})
		})
	}
}

func (s *AgentSuite) TestACallerToldToWaitStillHearsAboutATransferBesideAQuickTool() {
	s.onFakeClock(func() {
		lines := []string{"I am still calling them.", "Nobody has picked up yet."}
		s.asksForBoth([]string{"One second, I will do both."}, lines, "They are not there today.", &stubToolRunner{result: orderShips}, toSales, quickLookup)

		s.nobodyAnswers()

		s.Equal([]string{"One second, I will do both.", lines[0], lines[1], "They are not there today."}, s.heard())
	})
}

func (s *AgentSuite) TestACallerHearsThatASlowToolRunsAfterAQuickOneCameBack() {
	s.onFakeClock(func() {
		lines := []string{"Checking both for you.", "The parcel takes a little longer.", "Almost there with the parcel."}
		s.asksForBoth([]string{}, lines, "It is in Utrecht.", quickAndSlow(orderShips, parcelInUtrecht, 40*time.Second), quickLookup, slowParcel)

		time.Sleep(40 * time.Second)

		s.eventually(func() bool { return s.spokenText("It is in Utrecht.") }, "the answer never came")
		s.Equal(append(lines[:3:3], "It is in Utrecht."), s.heard())
		s.Equal([]string{orderShips, parcelInUtrecht}, s.lastAsked())
	})
}

func (s *AgentSuite) TestWordsASlowToolAsksToSayAreSaidAfterAQuickOneCameBack() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{}, []string{"Checking both for you."}, "Both are fine.", quickAndSlow(orderShips, parcelInUtrecht, 8*time.Second), quickLookup, slowParcel)

		s.agent.ToolUpdate(slowParcel.ID, "The courier is on the phone.", true, nil)
		time.Sleep(5 * time.Second)

		s.Equal([]string{"Checking both for you.", "The courier is on the phone."}, s.heard())
	})
}

func (s *AgentSuite) TestAPersonWhoAnswersATransferBesideAQuickToolIsIntroduced() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{}, []string{"Calling Sales now."}, "I should say nothing more.", &stubToolRunner{result: orderShips}, quickLookup, toSales)
		time.Sleep(5 * time.Second)

		s.speak(human)

		s.eventually(s.left, "the agent stayed on a call it had handed over")
		s.Equal([]string{"Calling Sales now.", aliceSummary}, s.heard())
		s.True(s.inHistory(orderShips), "the result of the quick tool was lost")
	})
}

func (s *AgentSuite) TestACallerWhoSpeaksDuringATransferBesideAQuickToolIsAnswered() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{}, []string{"Calling Sales now."}, "Yes, and your order ships tomorrow.", &stubToolRunner{result: orderShips}, quickLookup, toSales)
		time.Sleep(5 * time.Second)

		s.says(alice, "are you there?")

		s.eventually(func() bool { return s.spokenText("Yes, and your order ships tomorrow.") }, "the caller was not answered")
		s.Equal([]string{"Calling Sales now.", "Yes, and your order ships tomorrow."}, s.heard())
		s.Equal([]string{orderShips, stillRunningAnswer("transfer")}, s.lastAsked())
	})
}

// The agent can still be on the call after a cold transfer or a goodbye, and it must not talk about a wait then.
func (s *AgentSuite) TestAnAgentOnItsWayOutSaysNothingOfAWaitBesideAQuickTool() {
	for name, leaving := range map[string]llm.ToolCall{
		"cold transfer": toSupport,
		"end of a call": sayBye,
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.asksForBoth([]string{"Goodbye then."}, []string{"This takes a moment."}, "Your order ships.", &stubToolRunner{result: orderShips}, quickLookup, leaving)

				time.Sleep(30 * time.Second)

				s.True(s.spokenText("Goodbye then."))
				s.False(s.spokenText("This takes a moment."), "the agent talked about a wait on its way out")
			})
		})
	}
}

func (s *AgentSuite) TestALineIsNotSaidOverAReplyThatCanStart() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{"I will try both."}, []string{"Still at it."}, "Done.", &stubToolRunner{result: orderShips}, quickLookup, toSales)
		s.agent.mu.Lock()
		s.agent.pendingTools = 0
		s.agent.mu.Unlock()

		s.True(s.agent.floor().Owed)
		s.agent.sayComposed(s.ctx, alice, "Still at it.", updatePurpose, time.Now())

		s.Equal([]string{"I will try both."}, s.heard())
	})
}

func (s *AgentSuite) TestAnAgentThatHandedACallOverSaysNothingOfASlowToolBesideAQuickOne() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{"I am putting you through."}, []string{"This takes a moment."}, "Done.", quickAndSlow(orderShips, parcelInUtrecht, 40*time.Second), quickLookup, slowParcel, toSupport)

		time.Sleep(30 * time.Second)

		s.Len(transferredIn(s.reported()), 1)
		s.Equal([]string{"I am putting you through."}, s.heard())
	})
}

func (s *AgentSuite) TestAnAgentThatSaidGoodbyeSaysNothingOfASlowToolBesideAQuickOne() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{"Goodbye then."}, []string{"This takes a moment."}, "Done.", quickAndSlow(orderShips, parcelInUtrecht, 40*time.Second), quickLookup, slowParcel, sayBye)

		time.Sleep(30 * time.Second)

		s.Equal([]string{"Goodbye then."}, s.heard())
	})
}

func (s *AgentSuite) TestACallerHearsThatAWarmTransferRingsBesideAQuickAndASlowTool() {
	s.onFakeClock(func() {
		lines := []string{"Calling Sales and checking your parcel.", "Still ringing.", "No answer so far."}
		s.asksForBoth([]string{}, lines, "They are not there today.", quickAndSlow(orderShips, parcelInUtrecht, 30*time.Second), quickLookup, slowParcel, toSales)

		s.nobodyAnswers()

		heard := s.heard()
		s.Subset(heard, lines)
		s.Equal("They are not there today.", heard[len(heard)-1])
		s.Equal([]string{orderShips, parcelInUtrecht, nobodyAnswered}, s.lastAsked())
	})
}

// A reply can come due after sayComposed looked at the floor and before it takes the line.
func (s *AgentSuite) TestALineIsNotSaidWhenTheOwedReplyComesDueAsItIsSaid() {
	s.asksForBoth([]string{"I will try both."}, []string{"Still at it."}, "Done.", &stubToolRunner{result: orderShips}, quickLookup, toSales)
	s.Require().False(s.agent.floor().Owed)
	// The lock holds sayComposed between its two checks.
	s.agent.converse.mu.Lock()
	said := make(chan struct{})
	go func() {
		defer close(said)
		s.agent.sayComposed(s.ctx, alice, "Still at it.", updatePurpose, time.Now())
	}()
	time.Sleep(100 * time.Millisecond)
	s.agent.mu.Lock()
	s.agent.pendingTools = 0
	s.agent.mu.Unlock()
	s.agent.converse.mu.Unlock()
	select {
	case <-said:
	case <-time.After(settleFor):
		s.FailNow("sayComposed never came back")
	}

	s.Equal([]string{"I will try both."}, s.heard())
}

func (s *AgentSuite) TestAReplyThatWaitsForAKeyPressIsOwed() {
	s.onFakeClock(func() {
		s.join(true)
		s.agent.mu.Lock()
		s.agent.toolReply, s.agent.pendingTools = true, 1
		s.agent.toolsRunning = map[string]string{"keys": toolPress}
		s.agent.mu.Unlock()

		s.True(s.agent.floor().Owed)
	})
}
