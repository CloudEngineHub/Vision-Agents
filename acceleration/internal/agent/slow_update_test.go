package agent

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
)

// slowLine is how long the model needs for an update in these tests: longer than composeTimeout, and shorter than
// updateTimeout.
const slowLine = 8 * time.Second

// stillCalling is the update the model writes while Sales rings.
const stillCalling = "Still calling them."

// waitsForASlowUpdate has alice wait for a parcel lookup that lasts as long as work. It returns once the model has
// spent written on the first update. That update takes the model slowLine, and later lines take no time.
func (s *AgentSuite) waitsForASlowUpdate(work, written time.Duration) time.Time {
	start := time.Now()
	s.waitsForTheParcel([]string{willLook}, work, slowLine, 0)
	s.waitsForAnUpdateRequest()
	time.Sleep(written)
	return start
}

func (s *AgentSuite) waitsForAnUpdateRequest() {
	s.Require().Eventually(func() bool { return len(s.model.composeRequests()) == 1 }, 20*time.Second, 10*time.Millisecond,
		"no update was asked for")
}

func (s *AgentSuite) TestACallerHearsBothUpdatesFromAModelThatNeedsFiveSecondsForEach() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTheParcel([]string{willLook}, time.Minute, 5*time.Second)

		time.Sleep(14900 * time.Millisecond)
		s.Equal([]string{willLook}, s.heard())
		time.Sleep(700 * time.Millisecond)
		s.Equal([]string{willLook, "Still looking."}, s.heard())

		time.Sleep(43 * time.Second)
		s.Equal([]string{willLook, "Still looking.", "Looking further."}, s.heard())
		s.Len(s.askedAfter(start), 2)
	})
}

func (s *AgentSuite) TestOnlyAnUpdateMayTakeLongerThanThreeSeconds() {
	for name, purpose := range map[string]string{
		"a hold line": holdPurpose, "a check-in": idlePurpose, "a question again": answerPurpose,
		"a greeting": fmt.Sprintf(greetPurpose, "Welcome."), "a tool's status": fmt.Sprintf(statusPurpose, "at the depot"),
	} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				s.join(true)
				s.model.composes, s.model.composeTakes = []string{"Too late."}, []time.Duration{composeTimeout + time.Second}

				s.agent.checkIn(alice, purpose)

				time.Sleep(composeTimeout - time.Millisecond)
				s.True(s.agent.Busy())
				time.Sleep(2 * time.Millisecond)
				s.False(s.agent.Busy())
				time.Sleep(2 * time.Second)
				s.Empty(s.heard())
			})
		})
	}
}

func (s *AgentSuite) TestACallerWhoSpeaksIsAnsweredAtOnceAndNeverHearsTheSlowUpdate() {
	s.onFakeClock(func() {
		s.waitsForASlowUpdate(time.Minute, 4*time.Second)
		s.model.mu.Lock()
		s.model.then = []string{"Yes, I am here."}
		s.model.mu.Unlock()
		spoke := time.Now()

		s.says(alice, "hello? are you there?")
		s.eventually(func() bool { return s.spokenText("Yes, I am here.") }, "the caller was not answered")

		s.Less(time.Since(spoke), time.Second)
		time.Sleep(slowLine)
		s.False(s.spokenText("Still looking."))
	})
}

// cutLines returns how many requests for a line ended before the model answered.
func (s *AgentSuite) cutLines() int {
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	return s.model.composeCut
}

// ringsForASlowModel has Sales ring while the model needs slowLine for an update.
func (s *AgentSuite) ringsForASlowModel() {
	s.ringsWarm(warmTransfer)
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.composes, s.model.composeTakes = []string{stillCalling}, []time.Duration{slowLine}
}

func (s *AgentSuite) TestAPersonWhoAnswersDuringASlowUpdateIsIntroducedAtOnce() {
	s.onFakeClock(func() {
		s.ringsForASlowModel()
		time.Sleep(14 * time.Second)
		s.Require().Len(s.model.composeRequests(), 1)
		joined := time.Now()

		s.finishesSaying(s.joinsAndIsIntroduced())
		s.eventually(s.left, "the agent stayed")

		s.Less(time.Since(joined), 4*time.Second)
		s.False(s.spokenText(stillCalling))
	})
}

// finishesDuringASlowUpdate has the agent leave once the model has spent written on an update. It returns how long the
// agent took, after a wait in which the late line could still be said.
func (s *AgentSuite) finishesDuringASlowUpdate(written time.Duration) time.Duration {
	s.ringsForASlowModel()
	s.waitsForAnUpdateRequest()
	time.Sleep(written)
	finishing := time.Now()
	s.Require().NoError(s.agent.Finish(s.ctx))
	took := time.Since(finishing)
	time.Sleep(slowLine - written)
	s.Equal([]string{"One moment."}, s.heard(), "a line was said after Finish returned")
	return took
}

func (s *AgentSuite) TestALeavingAgentWaitsForAnUpdateUntilItIsThreeSecondsOld() {
	s.onFakeClock(func() {
		s.InDelta(2, s.finishesDuringASlowUpdate(time.Second).Seconds(), 0.1)
	})
}

func (s *AgentSuite) TestALeavingAgentCancelsAnOlderUpdateAndLogsNoFailure() {
	s.onFakeClock(func() {
		s.logs = &logLines{}

		s.InDelta(0, s.finishesDuringASlowUpdate(4*time.Second).Seconds(), 0.1)

		s.Empty(s.logs.records(unwritten))
	})
}

// The caller must not hear the update that is too old to wait for, also while speech still plays out.
func (s *AgentSuite) TestALeavingAgentCancelsAnOlderUpdateWhileItsSpeechPlaysOut() {
	s.onFakeClock(func() {
		s.ringsForASlowModel()
		s.waitsForAnUpdateRequest()
		time.Sleep(4 * time.Second)
		s.edge.holdSpeech(true)
		time.AfterFunc(6*time.Second, func() { s.edge.holdSpeech(false) })

		s.Require().NoError(s.agent.Finish(s.ctx))

		s.Equal([]string{"One moment."}, s.heard())
	})
}

// holdsLines has the model finish no line, not even when its request is cancelled, until the returned channel is closed.
func (s *AgentSuite) holdsLines() chan struct{} {
	written := make(chan struct{})
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.model.holdCompose, s.model.composeTakes = written, nil
	return written
}

func (s *AgentSuite) TestALineThatArrivesAfterItsRequestWasCancelledIsNotSaid() {
	s.onFakeClock(func() {
		s.ringsForASlowModel()
		written := s.holdsLines()
		s.waitsForAnUpdateRequest()
		time.Sleep(4 * time.Second)

		finishing, cancel := context.WithTimeout(s.ctx, time.Second)
		defer cancel()
		err := s.agent.Finish(finishing)
		close(written)
		time.Sleep(500 * time.Millisecond)

		s.NoError(err)
		s.False(s.spokenText(stillCalling))
	})
}

func (s *AgentSuite) TestAFinishThatRunsOutOfTimeCancelsTheUpdateAndTheCallerStillHearsTwo() {
	s.onFakeClock(func() {
		s.waitsForTheParcel([]string{willLook}, time.Minute)
		written := s.holdsLines()
		s.waitsForAnUpdateRequest()
		finishing, cancel := context.WithTimeout(s.ctx, time.Second)
		defer cancel()

		s.ErrorIs(s.agent.Finish(finishing), context.DeadlineExceeded)

		close(written)
		time.Sleep(20 * time.Second)
		s.Equal([]string{willLook, "Looking further.", "Nearly there."}, s.heard())
	})
}

func (s *AgentSuite) TestAFinishThatIsCutCancelsTheUpdateAndTheCallerHearsTheNext() {
	s.onFakeClock(func() {
		s.waitsForASlowUpdate(time.Minute, 4*time.Second)

		s.NoError(s.agent.finishUnless(s.ctx, func() bool { return true }))

		time.Sleep(6 * time.Second)
		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAHangupDuringAnUpdateLogsNoFailure() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.waitsForASlowUpdate(time.Minute, time.Second)

		s.Require().NoError(s.agent.Close())

		time.Sleep(time.Second)
		s.Equal(1, s.cutLines())
		s.Empty(s.logs.records(unwritten))
	})
}

func (s *AgentSuite) TestAnUpdateTheAgentIsAboutToSayKeepsItBusy() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		busy := make(chan bool, 1)
		s.ringsForASlowModel()
		s.logs.onceAfter(choseLine, func() { busy <- s.agent.Busy() })

		time.Sleep(20 * time.Second)

		s.Require().Len(busy, 1, "the update was never said")
		s.True(<-busy)
	})
}

func (s *AgentSuite) TestASlowUpdateTheVoiceRefusesCountsAsOneOfTheTwo() {
	s.onFakeClock(func() {
		start := s.waitsForASlowUpdate(2*time.Minute, time.Second)
		s.voice.mu.Lock()
		s.voice.refuses = errors.New("no voice today")
		s.voice.mu.Unlock()
		time.Sleep(slowLine)
		s.voice.mu.Lock()
		s.voice.refuses = nil
		s.voice.mu.Unlock()

		time.Sleep(90 * time.Second)

		s.Len(s.askedAfter(start), 2)
	})
}

func (s *AgentSuite) TestAnUpdateWrittenBeforeOneOfTwoToolsEndedIsNotSaidAfterIt() {
	s.onFakeClock(func() {
		start := time.Now()
		s.waitsForTwoTools(time.Minute, 14*time.Second, slowLine, 0)

		time.Sleep(20 * time.Second)

		s.Equal([]string{willLook, "Looking further."}, s.heard())
		s.Equal([]int{10, 15}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAnUpdateThatIsAlreadyWrittenWhenAToolEndsIsNotSaidAfterIt() {
	s.onFakeClock(func() {
		s.waitsForTheParcel([]string{willLook}, time.Minute)
		written := s.holdsLines()
		s.waitsForAnUpdateRequest()
		time.Sleep(4 * time.Second)

		// The agent takes the written line, and then waits for this lock before it says the line.
		s.agent.converse.mu.Lock()
		close(written)
		taken := false
		for range 10_000_000 {
			s.agent.mu.Lock()
			taken = s.agent.composing
			s.agent.mu.Unlock()
			if taken {
				break
			}
			runtime.Gosched()
		}
		// This is what the end of a tool does. A drop that waits for the lock again would come after the line.
		s.agent.mu.Lock()
		s.agent.hurryUpdateLocked()
		pending := s.agent.update != nil
		s.agent.mu.Unlock()
		s.agent.converse.mu.Unlock()

		s.Require().True(taken, "the agent never took the line")
		s.False(pending, "the update is still pending after the tool ended")
		time.Sleep(6 * time.Second)
		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

// waitsForALookupThatEndsBadly has alice wait for two lookups. The second one takes parcel and returns failure, and it
// returns at once when it is cancelled. The first one runs for a minute.
func (s *AgentSuite) waitsForALookupThatEndsBadly(parcel time.Duration, failure error) {
	s.waitsForBothTools(&stubToolRunner{run: func(ctx context.Context, call llm.ToolCall) ([]llm.ContentPart, error) {
		takes, err := time.Minute, error(nil)
		if call.ID == slowParcel.ID {
			takes, err = parcel, failure
		}
		select {
		case <-time.After(takes):
		case <-ctx.Done():
			err = ctx.Err()
		}
		return llm.TextParts(parcelInUtrecht), err
	}}, slowLine, 0)
}

func (s *AgentSuite) TestAnUpdateWrittenBeforeAToolFailedIsNotSaidAfterIt() {
	s.onFakeClock(func() {
		s.waitsForALookupThatEndsBadly(14*time.Second, errors.New("the depot is down"))

		time.Sleep(20 * time.Second)

		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAnUpdateWrittenBeforeAToolWasCancelledIsNotSaidAfterIt() {
	s.onFakeClock(func() {
		s.waitsForALookupThatEndsBadly(time.Minute, nil)
		time.Sleep(14 * time.Second)

		s.agent.dropTool(slowParcel.Name)
		time.Sleep(6 * time.Second)

		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAnUpdateThatRunsOutOfTimeIsLogged() {
	s.onFakeClock(func() {
		s.logs = &logLines{}
		s.waitsForTheParcel([]string{willLook}, time.Minute, tooSlow)

		time.Sleep(22 * time.Second)

		records := s.logs.records(unwritten)
		s.Require().Len(records, 1)
		s.Equal(kindUpdate, records[0]["kind"])
	})
}

func (s *AgentSuite) TestAnUpdateMayTakeTenSeconds() {
	for takes, first := range map[time.Duration]string{
		9500 * time.Millisecond: "Still looking.", 10500 * time.Millisecond: "Looking further.",
	} {
		s.Run(takes.String(), func() {
			s.onFakeClock(func() {
				s.waitsForTheParcel([]string{willLook}, time.Minute, takes, 0)

				time.Sleep(22 * time.Second)

				s.Equal([]string{willLook, first}, s.heard())
			})
		})
	}
}

func (s *AgentSuite) TestAToolThatEndsLeavesAnUpdateThreeSecondsFromItsRequest() {
	for takes, first := range map[time.Duration]string{
		composeTimeout - time.Millisecond: "Still looking.", composeTimeout + 500*time.Millisecond: "Looking further.",
	} {
		s.Run(takes.String(), func() {
			s.onFakeClock(func() {
				s.waitsForTwoTools(time.Minute, 11*time.Second, takes, 0)

				time.Sleep(20 * time.Second)

				s.Equal([]string{willLook, first}, s.heard())
			})
		})
	}
}

func (s *AgentSuite) TestAToolThatEndsCutsOnlyTheUpdateBeingWrittenThen() {
	s.onFakeClock(func() {
		s.waitsForTwoTools(time.Minute, 11*time.Second, time.Second, 2*time.Second)
		s.model.mu.Lock()
		s.model.composes[0] = ""
		s.model.mu.Unlock()
		time.Sleep(11700 * time.Millisecond)

		// The caller makes a sound after the empty line, so the agent asks for the next update at once.
		s.agent.duplex.Heard(alice, "hmm", true)
		time.Sleep(4 * time.Second)

		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestAnUpdateReplacedForNewWorkIsOneOfTheNineTries() {
	s.onFakeClock(func() {
		s.delegates()
		s.skills.Skills[0].Deadline = time.Hour
		start := time.Now()
		s.tracksParcels([]string{willLook}, 10*time.Minute, tooSlow)
		s.model.then, s.subagent.reply = []string{`<ask skill="think">one</ask>`}, nil
		s.asksForTheParcel()
		s.waitsForAnUpdateRequest()

		_, err := s.agent.RespondTo(s.ctx, "and think about this one", nil, options.LLM{})
		s.Require().NoError(err)
		time.Sleep(6 * time.Second)
		s.Equal(1, s.cutLines(), "the agent asks for two updates at once")
		time.Sleep(9 * time.Minute)

		s.askedAbout(start, 10, 15, 25, 35, 45, 55, 65, 75, 85)
	})
}

func (s *AgentSuite) TestAnUpdateWrittenBeforeASubagentsWorkWasDroppedIsNotSaidAfterIt() {
	s.onFakeClock(func() {
		s.delegates()
		s.skills.Skills = append(s.skills.Skills, harness.Skill{
			Name: "weigh", Description: "comparisons", Instructions: "weigh it", Deadline: time.Minute,
		})
		s.join(true)
		s.model.reply = []string{willLook + ` <ask skill="think">one</ask><ask skill="weigh">two</ask>`}
		s.model.composes = []string{"Still looking.", "Looking further."}
		s.model.composeTakes = []time.Duration{slowLine, 0}
		s.subagent.reply = nil
		start := time.Now()
		s.asksForTheParcel()
		time.Sleep(14 * time.Second)

		s.Require().NoError(s.agent.harness.CancelSkill("weigh"))
		time.Sleep(6 * time.Second)

		s.Equal([]string{willLook, "Looking further."}, s.heard())
		s.Equal([]int{10, 15}, s.askedAfter(start))
	})
}

func (s *AgentSuite) TestAHoldLineThatAFreshUpdateKeepsOutLeavesTheNextWorkItsUpdates() {
	s.onFakeClock(func() {
		start := time.Now()
		s.tracksParcels([]string{willLook}, time.Minute, composeTimeout+500*time.Millisecond, 0)
		s.asksForTheParcel()
		s.waitsForAnUpdateRequest()
		s.tracksAnotherParcel()

		// A typed turn starts the second lookup while the first one runs, so no work ends.
		_, err := s.agent.RespondTo(s.ctx, "and my other parcel?", nil, options.LLM{})
		s.Require().NoError(err)
		time.Sleep(9 * time.Second)

		s.Equal([]int{10, 15}, s.askedAfter(start))
		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}

func (s *AgentSuite) TestWhatAToolSaysDoesNotWaitForASlowUpdate() {
	for name, verbatim := range map[string]bool{"a status": false, "words to say as written": true} {
		s.Run(name, func() {
			s.onFakeClock(func() {
				start := s.waitsForASlowUpdate(time.Minute, 4*time.Second)
				// depot is the line the model writes for the status and also the words the tool sends verbatim,
				// so both cases expect the caller to hear the same line.
				const depot = "Looking further."

				s.agent.ToolUpdate("call-1", depot, verbatim, nil)

				time.Sleep(presenceTick + 50*time.Millisecond)
				s.Equal([]string{willLook, depot}, s.heard())
				s.Equal(1, s.cutLines(), "the model still writes the update")
				time.Sleep(9 * time.Second)
				s.Equal([]string{willLook, depot}, s.heard())
				time.Sleep(2 * time.Second)
				asked := s.askedAfter(start)
				s.InDelta(24, asked[len(asked)-1], 1, "the next update is not ten seconds after the tool's words")
			})
		})
	}
}

func (s *AgentSuite) TestASlowUpdateWrittenAfterTheAgentSpokeIsNotOneOfTheTwo() {
	s.onFakeClock(func() {
		start := s.waitsForASlowUpdate(2*time.Minute, time.Second)

		s.Require().NoError(s.agent.Say(s.ctx, "The depot is open."))
		time.Sleep(100 * time.Second)

		s.Equal([]string{willLook, "The depot is open.", "Looking further.", "Nearly there."}, s.heard())
		s.askedAbout(start, 10, 21, 36)
	})
}

func (s *AgentSuite) TestANewSettingDoesNotWaitForASlowUpdateAndGivesItBack() {
	s.onFakeClock(func() {
		s.join(true)
		s.model.composes, s.model.composeTakes = []string{"Still looking.", "Looking further."}, []time.Duration{slowLine, 0}
		s.agent.mu.Lock()
		s.agent.toolsRunning = map[string]string{"call-1": slowParcel.Name}
		s.agent.mu.Unlock()
		s.Require().NoError(s.agent.Say(s.ctx, willLook))
		s.waitsForAnUpdateRequest()
		time.Sleep(4 * time.Second)
		changing := time.Now()

		s.Require().NoError(s.agent.quiesce(s.ctx, false))

		s.Zero(time.Since(changing))
		time.Sleep(3 * time.Second)
		s.agent.endSwitching()
		time.Sleep(6 * time.Second)
		s.Equal([]string{willLook, "Looking further."}, s.heard())
	})
}
