package agent

import (
	"context"
	"errors"
	"testing/synctest"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// tooSlow is longer than the agent waits for any line.
const tooSlow = updateTimeout + time.Second

// willLook is what the agent says before it starts to look for the parcel.
const willLook = "One second."

// tracksParcels joins an agent whose parcel lookup lasts as long as work says. The model answers the caller
// with said, and takes gives the time the model needs for each later line.
func (s *AgentSuite) tracksParcels(said []string, work time.Duration, takes ...time.Duration) {
	s.ownsTools("")
	s.tools.Tools = append(s.tools.Tools, harness.Tool{Name: slowParcel.Name, Description: "track a parcel"})
	s.join(true)
	s.agent.options.ToolRunner = quickAndSlow("", parcelInUtrecht, work)
	s.model.reply, s.model.then = said, []string{"It is in Utrecht."}
	s.model.composes = []string{"Still looking.", "Looking further.", "Nearly there.", "One more depot.", "Last depot."}
	s.model.composeTakes = takes
	s.asksFor(slowParcel.Name, slowParcel.Arguments)
}

func (s *AgentSuite) asksForTheParcel() {
	s.speak(alice)
	s.says(alice, "where is my parcel")
}

// waitsForTheParcel has alice ask tracksParcels' agent for a parcel.
func (s *AgentSuite) waitsForTheParcel(said []string, work time.Duration, takes ...time.Duration) {
	s.tracksParcels(said, work, takes...)
	s.asksForTheParcel()
}

// askedAfter returns how long after start the model was asked for each line, to the second.
func (s *AgentSuite) askedAfter(start time.Time) []int {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	var seconds []int
	for _, at := range s.model.composedAt {
		seconds = append(seconds, int(at.Sub(start)/time.Second))
	}
	return seconds
}

// askedAbout checks when the model was asked for each line, in seconds after start, with one tick of drift allowed per
// line. A request that ran for updateTimeout can end on the agent's tick, and then later requests are a tick late.
func (s *AgentSuite) askedAbout(start time.Time, want ...int) {
	asked := s.askedAfter(start)
	s.Require().Len(asked, len(want), "%v", asked)
	for i := range want {
		s.InDelta(want[i], asked[i], float64(i+1)*presenceTick.Seconds(), "%v", asked)
	}
}

func (s *AgentSuite) TestACallerHearsAnUpdateOnceTheModelStopsBeingTooSlow() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, tooSlow, tooSlow, 0)

		time.Sleep(59 * time.Second)

		s.Equal([]string{willLook, "Nearly there.", "One more depot."}, s.heard())
		s.askedAbout(start, 10, 20, 30, 45)
	})
}

func (s *AgentSuite) TestAnUpdateTheModelIsTooSlowForLeavesTheCallerBothUpdates() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, tooSlow, 0)

		time.Sleep(59 * time.Second)

		s.Equal([]string{willLook, "Looking further.", "Nearly there."}, s.heard())
		s.askedAbout(start, 10, 20, 35)
	})
}

func (s *AgentSuite) TestAModelThatIsAlwaysTooSlowIsAskedForAnUpdateEveryTenSeconds() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, arrivalTimeout, tooSlow)

		time.Sleep(arrivalTimeout)

		s.askedAbout(start, 10, 20, 30, 40)
	})
}

func (s *AgentSuite) TestAModelThatFailsAtOnceIsNotAskedAgainAtOnce() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute)
		s.composeIsDown()

		time.Sleep(29 * time.Second)

		s.Equal([]int{10, 15, 20, 25}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAnUpdateTheModelLeavesEmptyIsAskedForAgain() {
	s.onFakeClock(func() {
		s.waitsForTheParcel([]string{willLook}, time.Minute)
		s.model.mu.Lock()
		s.model.composes = []string{"", "", "Still looking."}
		s.model.mu.Unlock()

		time.Sleep(29 * time.Second)

		s.Equal([]string{willLook, "Still looking."}, s.heard())
	})
}

func (s *AgentSuite) TestAModelThatWritesInTimeIsAskedForTwoUpdatesOnly() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 2*time.Minute, time.Second)

		time.Sleep(119 * time.Second)

		s.Equal([]string{willLook, "Still looking.", "Looking further."}, s.heard())
		s.Equal([]int{10, 26}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAHoldLineTheModelIsTooSlowForDoesNotDelayTheFirstUpdate() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{}, time.Minute, tooSlow, 0)

		time.Sleep(20 * time.Second)

		s.Equal([]int{0, 10}, s.askedAfter(start))
		s.Equal([]string{"Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAHoldLineTheModelIsTooSlowForDoesNotDelayAnUpdateThatIsAlreadyDue() {
	s.onFakeClock(func() {
		s.tracksParcels([]string{}, time.Minute, tooSlow, 0)
		// Update gets the parcel lookup now, so the caller's request below is not new work that resets the updates.
		s.False(s.agent.duplex.Update(workingOn(nil, []string{slowParcel.Name}), time.Now()))
		time.Sleep(20 * time.Second)
		start := time.Now()
		s.asksForTheParcel()

		time.Sleep(10 * time.Second)

		s.Equal([]int{0, 3}, s.askedAfter(start))
		s.Equal([]string{"Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAnUpdateWrittenAfterTheAgentSpokeCountsAsOneOfTheTwo() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 2*time.Minute, 2*time.Second, 0)
		time.Sleep(11 * time.Second)
		s.Require().Equal([]int{10}, s.askedAfter(start))

		s.Require().NoError(s.agent.Say(s.ctx, "The depot is open."))
		time.Sleep(100 * time.Second)

		s.Equal([]string{willLook, "The depot is open.", "Looking further."}, s.heard())
		s.Equal([]int{10, 26}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAnUpdateTheScreenRefusesIsNotAskedForAgain() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{}, []string{"Calling Sales.", "Still ringing."}, "Moving you to billing.",
			quickAndSlow(badResult, "", 0), quickLookup, toSales)
		s.screensInjection()
		start := time.Now()

		s.nobodyAnswers()

		s.Equal([]int{0, 10, 15}, s.askedAfter(start))
		s.False(s.spokenText("Still ringing."))
	})
}

func (s *AgentSuite) TestAnUpdateDueWhileAProviderIsSwitchedLeavesTheCallerBothUpdates() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, 0)
		time.Sleep(9 * time.Second)
		s.agent.switching.Store(true)
		time.Sleep(3 * time.Second)
		s.agent.switching.Store(false)

		time.Sleep(47 * time.Second)

		s.Equal([]int{15, 30}, s.askedAfter(start))
		s.Equal([]string{willLook, "Still looking.", "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAnUpdateDueWhileAnotherLineIsWrittenLeavesTheCallerBothUpdates() {
	s.onFakeClock(func() {
		s.tracksParcels([]string{}, time.Minute, 2*time.Second, 0)
		s.model.composes = []string{"", "Still looking.", "Looking further."}
		time.Sleep(20 * time.Second)
		start := time.Now()
		s.asksForTheParcel()
		time.Sleep(time.Second)

		// A tick can read the agent's state just before the hold line starts. This tick asks for an update while
		// the agent is still writing that line.
		before := s.agent.floor()
		s.Require().True(before.Composing)
		before.Composing = false
		s.agent.act(s.agent.converse.Tick(before))
		time.Sleep(50 * time.Second)

		s.Equal([]int{0, 6, 21}, s.askedAfter(start))
		s.Equal([]string{"Still looking.", "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAClosedAgentGivesNoUpdateBack() {
	s.onFakeClock(func() {
		s.join(true)
		s.Require().NoError(s.agent.Close())
		silent := time.Now().Add(-time.Hour)
		s.True(s.agent.duplex.Update("the render", silent))

		s.agent.checkIn(alice, updatePurpose)
		synctest.Wait()

		s.True(s.agent.duplex.Update("the render", silent), "a closed agent waits for a retry")
		s.False(s.agent.duplex.Update("the render", silent), "a closed agent got an update back")
	})
}

func (s *AgentSuite) TestAHoldLineThatIsNotAskedForGivesNoUpdateBack() {
	s.onFakeClock(func() {
		s.join(true)
		s.agent.switching.Store(true)
		silent := time.Now().Add(-time.Hour)
		s.True(s.agent.duplex.Update("the render", silent))

		s.agent.checkIn(alice, holdPurpose)

		s.True(s.agent.duplex.Update("the render", silent), "a hold line delays an update")
		s.False(s.agent.duplex.Update("the render", silent), "a hold line gives an update back")
		s.agent.switching.Store(false)
	})
}

func (s *AgentSuite) TestAHoldLineTheModelFailsToWriteGivesNoUpdateBack() {
	s.onFakeClock(func() {
		s.join(true)
		s.composeIsDown()
		silent := time.Now().Add(-time.Hour)
		s.True(s.agent.duplex.Update("the render", silent))

		s.agent.checkIn(alice, holdPurpose)
		synctest.Wait()

		s.True(s.agent.duplex.Update("the render", silent), "a hold line delays an update")
		s.False(s.agent.duplex.Update("the render", silent), "a hold line gives an update back")
	})
}

func (s *AgentSuite) TestAnAgentThatClosesWhileAnUpdateIsWrittenAsksForNoOther() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, tooSlow)
		time.Sleep(11 * time.Second)
		s.Require().Equal([]int{10}, s.askedAfter(start))

		s.Require().NoError(s.agent.Close())
		time.Sleep(time.Second)
		s.Equal(1, s.cutLines(), "the model still writes the update")
		time.Sleep(time.Minute)

		s.Equal([]int{10}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestALineIsSaidWhenSomebodyWasHeardBeforeTheAgentStartedOnIt() {
	s.joinHeard()
	s.model.composes = []string{"Anything else?"}
	// Somebody is heard after checkIn is called, and before checkIn can read the agent's state.
	s.logs.onceAfter(heardLine, func() {
		s.agent.mu.Lock()
		go func() {
			time.Sleep(10 * time.Millisecond)
			s.agent.lastHeardAt = time.Now()
			s.agent.mu.Unlock()
		}()
	})

	s.agent.checkIn(alice, idlePurpose)

	s.eventually(func() bool { return s.spokenText("Anything else?") }, "the line was dropped")
}

func (s *AgentSuite) TestAnAgentWithoutAVoiceAsksForNoLine() {
	s.onFakeClock(func() {
		s.join(true)
		voice := s.agent.tts
		s.agent.mu.Lock()
		s.agent.tts = nil
		s.agent.mu.Unlock()
		start := time.Now()

		s.agent.checkIn(alice, updatePurpose)
		synctest.Wait()

		s.Empty(s.askedAfter(start))
		s.agent.mu.Lock()
		s.agent.tts = voice
		s.agent.mu.Unlock()
	})
}

func (s *AgentSuite) TestAFailedUpdateDoesNotGiveARefusedOneAnotherTry() {
	s.onFakeClock(func() {
		s.asksForBoth([]string{}, []string{"Calling Sales.", "Still ringing."}, "Moving you to billing.",
			quickAndSlow(badResult, "", 0), quickLookup, toSales)
		s.screensInjection()
		s.model.mu.Lock()
		s.model.composeTakes = []time.Duration{0, 0, tooSlow, 0}
		s.model.mu.Unlock()
		start := time.Now()

		s.nobodyAnswers()

		// The hold line, a refused update, one the model was too slow for, and its retry, which is refused too.
		s.askedAbout(start, 0, 10, 15, 25)
		s.False(s.spokenText("Still ringing."))
	})
}

func (s *AgentSuite) TestASecondUpdateThatFailsLeavesTheCallerOneMore() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 2*time.Minute, 0, tooSlow, 0)

		time.Sleep(119 * time.Second)

		s.Equal([]string{willLook, "Still looking.", "Nearly there."}, s.heard())
		s.askedAbout(start, 10, 25, 35)
	})
}

func (s *AgentSuite) TestAFailureAfterTheCallerSpokeDoesNotDelayTheNextUpdate() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, tooSlow, 0)
		time.Sleep(11 * time.Second)
		s.Require().Equal([]int{10}, s.askedAfter(start))

		// What the agent does with words it decides not to answer: the updates start over.
		s.agent.duplex.Heard(alice, "hmm", true)
		time.Sleep(5 * time.Second)

		// The compose timeout and the agent's tick can fall on the same instant, so the second request is at 13 or
		// 14 s. A wait for the retry would put it at 15 s.
		asked := s.askedAfter(start)
		s.Require().Len(asked, 2)
		s.LessOrEqual(asked[1], 14)
	})
}

func (s *AgentSuite) TestAModelThatNeverWritesAnUpdateIsAskedForItNineTimes() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 10*time.Minute, tooSlow)

		time.Sleep(10*time.Minute - time.Second)

		s.askedAbout(start, 10, 20, 30, 40, 50, 60, 70, 80, 90)
	})
}

func (s *AgentSuite) TestAModelThatRecoversBeforeTheLimitStillWritesBothUpdates() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 2*time.Minute,
			tooSlow, tooSlow, tooSlow, tooSlow, tooSlow, tooSlow, tooSlow, tooSlow, 0)

		time.Sleep(119 * time.Second)

		s.askedAbout(start, 10, 20, 30, 40, 50, 60, 70, 80, 90, 105)
		s.Len(s.heard(), 3)
	})
}

// waitsForTwoTools has alice wait for an order lookup and a parcel lookup at once. The agent names the order lookup
// as its work first, and the parcel lookup after the order lookup ends.
func (s *AgentSuite) waitsForTwoTools(order, parcel time.Duration, takes ...time.Duration) {
	s.waitsForBothTools(callsLast(map[string]time.Duration{quickLookup.ID: order, slowParcel.ID: parcel}), takes...)
}

// waitsForBothTools is waitsForTwoTools with runner running the two lookups.
func (s *AgentSuite) waitsForBothTools(runner *stubToolRunner, takes ...time.Duration) {
	s.tracksParcels([]string{willLook}, 0, takes...)
	s.agent.options.ToolRunner = runner
	s.model.calls = []llm.ToolCall{{ID: quickLookup.ID, Name: quickLookup.Name, Arguments: slowParcel.Arguments}, slowParcel}
	s.asksForTheParcel()
}

// callsLast runs each call for the time that lasts gives its ID.
func callsLast(lasts map[string]time.Duration) *stubToolRunner {
	return &stubToolRunner{run: func(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
		select {
		case <-time.After(lasts[call.ID]):
		case <-ctx.Done():
		}
		return llm.TextParts(parcelInUtrecht), nil
	}}
}

// nextParcel is the ID of the lookup that tracksAnotherParcel has the model ask for.
const nextParcel = "next"

// tracksAnotherParcel has the model answer the parcel lookup with a second one, a moment after the first ends.
func (s *AgentSuite) tracksAnotherParcel() {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.takes, s.model.then = 1500*time.Millisecond, []string{}
	s.model.callsOn = 2
	s.model.calls = []llm.ToolCall{{ID: nextParcel, Name: slowParcel.Name, Arguments: `{"parcel":"second"}`}}
}

func (s *AgentSuite) composeIsDown() {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.composeFails = errors.New("down")
}

func (s *AgentSuite) TestTheLimitOfNineHoldsWhenOneOfTwoToolsEnds() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTwoTools(32*time.Second, 10*time.Minute)
		s.composeIsDown()

		time.Sleep(10*time.Minute - time.Second)

		s.Equal([]int{10, 15, 20, 25, 30, 35, 40, 45, 50}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestALineThatFailsAfterOneOfTwoToolsEndedIsOneOfTheNineTries() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTwoTools(12*time.Second, 10*time.Minute, tooSlow)

		time.Sleep(10*time.Minute - time.Second)

		s.askedAbout(start, 10, 15, 25, 35, 45, 55, 65, 75, 85)
		s.Equal(15, s.askedAfter(start)[1])
	})
}

func (s *AgentSuite) TestTheCallerHearsTwoMoreUpdatesWhenOneOfTwoToolsEnds() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTwoTools(32*time.Second, 2*time.Minute, 0)

		time.Sleep(119 * time.Second)

		s.Equal([]int{10, 25, 35, 50}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAToolThatRunsAgainIsUpdatedOnAfterTheAgentStoppedAskingAboutItsFirstRun() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 2*time.Minute)
		s.composeIsDown()
		time.Sleep(time.Minute)
		s.Require().Len(s.askedAfter(start), 9)
		s.tracksAnotherParcel()

		time.Sleep(3 * time.Minute)

		// The request at 121 s is for the first line about the second lookup, which is not an update.
		s.Equal([]int{121, 122, 127, 132, 137, 142, 147, 152, 157, 162}, s.askedAfter(start)[9:])
	})
}

func (s *AgentSuite) TestALineThatFailsAfterItsToolEndedGivesTheNextRunNoUpdateBack() {
	s.onFakeClock(func() {
		start := time.Now()
		s.tracksParcels([]string{willLook}, 0, tooSlow, 0)
		s.model.calls = []llm.ToolCall{slowParcel}
		s.agent.options.ToolRunner = callsLast(map[string]time.Duration{slowParcel.ID: 11 * time.Second, nextParcel: 2 * time.Minute})
		s.asksForTheParcel()
		time.Sleep(5 * time.Second)
		s.tracksAnotherParcel()

		time.Sleep(100 * time.Second)

		s.Equal([]int{10, 15}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestACallerWhoSpeaksIsUpdatedOnAgainAfterTheAgentStoppedAsking() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, 10*time.Minute)
		s.composeIsDown()
		time.Sleep(time.Minute)
		s.Require().Len(s.askedAfter(start), 9)

		s.agent.duplex.Heard(alice, "hmm", true)
		time.Sleep(time.Minute)

		s.Len(s.askedAfter(start), 18)
	})
}
