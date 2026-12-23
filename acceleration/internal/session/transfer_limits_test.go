package session

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llmrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/ttsrouter"
)

const (
	aliceNeedsARefund = "Alice needs a refund."

	toSales   = `{"destination":"Sales","summary":"` + aliceNeedsARefund + `"}`
	toSupport = `{"destination":"Support"}`

	// unansweredAfter is how long the agent waits for a person to answer a warm transfer.
	unansweredAfter = 45 * time.Second

	dialled            = "dialled"
	transferUnanswered = "nobody answered the transfer"
	transferSpent      = "3 transfers in this conversation did not finish"
	transferRinging    = "may still be ringing"
	transferNotAsked   = "the caller has not spoken since"
	transferInProgress = "another transfer in this conversation is still in progress"
)

// ringingPhone is a phone line where every transfer rings and nobody answers.
type ringingPhone struct {
	mu    sync.Mutex
	dials int
	// stuck, if set, makes every dial wait until the channel is closed, also a cancelled dial.
	stuck chan struct{}
}

func (p *ringingPhone) Transfer(context.Context, string, time.Duration) (string, error) {
	p.mu.Lock()
	p.dials++
	stuck := p.stuck
	p.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
	return "", nil
}

func (p *ringingPhone) StopRinging(context.Context, string) {}

func (p *ringingPhone) SendDigits(context.Context, string) error { return nil }
func (p *ringingPhone) Placed() bool                             { return false }

func (p *ringingPhone) dialled() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dials
}

// phoneSession is a session whose voice agents and written agents can both transfer the caller.
type phoneSession struct {
	*Session
	s      *TransferLimitsSuite
	phone  *ringingPhone
	model  *stubLLM
	events <-chan Event
	// ears, voice and edge are those of the agent that is on the call now.
	ears    *stubSTT
	voice   *stubTTS
	edge    *quietEdge
	asked   int
	results map[string]string
}

type TransferLimitsSuite struct{ suite.Suite }

func TestTransferLimitsSuite(t *testing.T) { suite.Run(t, new(TransferLimitsSuite)) }

func (s *TransferLimitsSuite) onFakeClock(body func()) {
	outer := s.T()
	synctest.Test(outer, func(t *testing.T) {
		s.SetT(t)
		defer s.SetT(outer)
		body()
	})
}

// opens creates a session in writing and then starts its voice, as an app does.
func (s *TransferLimitsSuite) opens() *phoneSession {
	logger := slog.New(slog.DiscardHandler)
	p := &phoneSession{s: s, phone: &ringingPhone{}, model: &stubLLM{reply: "One moment."}, results: map[string]string{}}
	hearing, reasoning, speech := sttrouter.NewRegistry(), llmrouter.NewRegistry(), ttsrouter.NewRegistry()
	hearing.Register("stub", func(routing.Spec) (stt.STT, error) {
		p.ears = &stubSTT{emitter: stt.NewEmitter(64)}
		return p.ears, nil
	})
	reasoning.Register("stub", func(routing.Spec) (llmrouter.Provider, error) { return p.model, nil })
	speech.Register("stub", func(routing.Spec) (tts.TTS, error) {
		p.voice = &stubTTS{emitter: tts.NewEmitter(64)}
		s.T().Cleanup(p.voice.holds(aliceNeedsARefund))
		return p.voice, nil
	})
	transcriber, err := sttrouter.New(sttrouter.Options{Config: stubConfig(), Registry: hearing, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(transcriber.Close)
	reasoner, err := llmrouter.New(llmrouter.Options{Config: stubConfig(), Registry: reasoning, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(reasoner.Close)
	speaker, err := ttsrouter.New(ttsrouter.Options{Config: stubConfig(), Registry: speech, Logger: logger})
	s.Require().NoError(err)
	s.T().Cleanup(speaker.Close)
	tools, err := harness.DefaultTools()
	s.Require().NoError(err)

	manager, err := NewManager(ManagerOptions{
		Permissions: shadowPermissions, LLM: reasoner, STT: transcriber, TTS: speaker, Logger: logger,
		Edge: func(context.Context, Spec, streamapp.Bound, *slog.Logger) (agent.Edge, error) {
			return newQuietEdge(), nil
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = manager.Shutdown() })
	spec := voiceSpec(store.AgentLimits{MaxDurationSeconds: intPtr(0), MaxIdleTimeoutSeconds: intPtr(0)})
	spec.Text = true
	p.Session, err = manager.Create(s.T().Context(), spec)
	s.Require().NoError(err)
	// A phone line needs a database, so the test gives each agent a phone of its own here.
	p.build = func(_ context.Context, spec Spec) (*agent.Agent, error) {
		built := agent.Options{
			CustomerID: spec.CustomerID, Text: spec.Text, Tools: tools, Telephony: p.phone, Logger: logger,
			LLM: reasoner, LLMTarget: "en-low-latency",
			STT: transcriber, STTTarget: "en-low-latency",
			TTS: speaker, TTSTarget: "en-low-latency",
			Destinations: []agent.Destination{
				{Name: "Sales", Number: "+15550001111", Warm: true}, {Name: "Support", Number: "+15550002222"},
			},
		}
		if !spec.Text {
			p.edge = newQuietEdge()
			built.Edge = p.edge
		}
		return agent.New(built)
	}
	events, detach := p.Watch()
	s.T().Cleanup(detach)
	p.events = events
	p.startsVoice()
	return p
}

func (p *phoneSession) startsVoice() { p.s.Require().NoError(p.StartVoice(p.s.T().Context(), Call{})) }
func (p *phoneSession) stopsVoice()  { p.s.Require().NoError(p.StopVoice(p.s.T().Context())) }

func (p *phoneSession) restartsVoice() {
	p.stopsVoice()
	p.startsVoice()
}

// speaks has the caller say something on the call, and the model answer with a transfer. It returns
// what came of the transfer.
func (p *phoneSession) speaks(arguments string) string {
	return p.transfers(arguments, func() {
		alice := stt.Participant{ID: "alice"}
		p.edge.inbound <- agent.InboundAudio{Participant: alice,
			Audio: audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}}
		synctest.Wait()
		p.ears.emitter.Send(stt.Transcript{Participant: alice, Mode: stt.ModeFinal, Language: "en", Confidence: 1,
			Text: fmt.Sprintf("could you get me a person, attempt %d", p.asked)})
	})
}

// personJoins has the person of a ringing transfer make a sound on the call.
func (p *phoneSession) personJoins() {
	p.edge.inbound <- agent.InboundAudio{Participant: stt.Participant{ID: "human"},
		Audio: audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}}
	time.Sleep(500 * time.Millisecond)
}

// personIsIntroduced has the person of a ringing transfer join, and returns while the agent says the introduction.
func (p *phoneSession) personIsIntroduced() {
	p.personJoins()
	p.s.Require().False(p.introduces(), "the introduction has already begun")
	p.s.Require().Eventually(p.introduces, 5*time.Second, 10*time.Millisecond, "the introduction never began")
}

// introduces reports whether the agent has begun an introduction since voice started.
func (p *phoneSession) introduces() bool {
	return slices.ContainsFunc(p.voice.spoken(), func(said tts.Request) bool { return said.Text == aliceNeedsARefund })
}

// isPrompted has the app's server write to the agent. The agent does not count that as the caller
// speaking.
func (p *phoneSession) isPrompted(arguments string) string {
	return p.types(p.s.T().Context(), arguments)
}

func (p *phoneSession) types(ctx context.Context, arguments string) string {
	return p.transfers(arguments, func() {
		_, err := p.Respond(ctx, fmt.Sprintf("get the caller a person, attempt %d", p.asked), nil, options.LLM{})
		p.s.Require().NoError(err)
	})
}

func (p *phoneSession) transfers(arguments string, ask func()) string {
	p.asked++
	id, dials := fmt.Sprintf("call-%d", p.asked), p.phone.dialled()
	p.model.mu.Lock()
	p.model.calls, p.model.called = []llm.ToolCall{{ID: id, Name: "transfer", Arguments: arguments}}, false
	p.model.mu.Unlock()
	ask()
	p.s.Require().Eventually(func() bool { return p.phone.dialled() > dials || p.result(id) != "" },
		unansweredAfter/3, 10*time.Millisecond, "the model's transfer came to nothing")
	if p.phone.dialled() > dials {
		return dialled
	}
	return p.result(id)
}

// result is what the model was told about a transfer, or empty while that transfer has no result.
func (p *phoneSession) result(id string) string {
	for len(p.events) > 0 {
		if ran, ok := (<-p.events).(agent.ToolRan); ok {
			p.results[ran.ID] = ran.Result
		}
	}
	return p.results[id]
}

// nobodyAnswers waits until the transfer that rings is given up, and returns what the model was told.
func (p *phoneSession) nobodyAnswers() string {
	time.Sleep(unansweredAfter + time.Second)
	return p.result(fmt.Sprintf("call-%d", p.asked))
}

// cutsARingingTransfer stops voice while a warm transfer rings, and checks that the next transfer is
// refused until that phone has stopped ringing for sure.
func (p *phoneSession) cutsARingingTransfer(next string) {
	p.s.Equal(dialled, p.speaks(toSales))
	rang := time.Now()
	time.Sleep(10 * time.Second)

	p.stopsVoice()
	p.s.Contains(p.isPrompted(next), transferRinging)
	p.startsVoice()
	p.s.Contains(p.speaks(next), transferRinging)
	time.Sleep(time.Until(rang.Add(unansweredAfter - 2*time.Second)))
	p.s.Contains(p.speaks(next), transferRinging)
	p.s.Equal(1, p.phone.dialled())
	time.Sleep(time.Until(rang.Add(unansweredAfter + time.Second)))
	p.s.Equal(dialled, p.speaks(next))
}

func (s *TransferLimitsSuite) TestTheCountOfUnansweredTransfersGoesOnWhenVoiceRestarts() {
	for before := 1; before <= 3; before++ {
		s.Run(fmt.Sprintf("%d before", before), func() {
			s.onFakeClock(func() {
				p := s.opens()
				for try := 1; try <= 3; try++ {
					s.Equal(dialled, p.speaks(toSales))
					told := transferUnanswered
					if try == 3 {
						told = transferSpent
					}
					s.Contains(p.nobodyAnswers(), told)
					if try == before {
						p.restartsVoice()
					}
				}

				s.Contains(p.speaks(toSales), transferSpent)
				s.Equal(3, p.phone.dialled())
			})
		})
	}
}

func (s *TransferLimitsSuite) TestTheLimitsStayWhenVoiceStopsAndStartsSeveralTimes() {
	s.onFakeClock(func() {
		p := s.opens()
		byCaller := routing.WithCaller(s.T().Context(), routing.Caller{UserID: "alice"})
		s.Equal(dialled, p.speaks(toSales))
		s.Contains(p.nobodyAnswers(), transferUnanswered)
		p.stopsVoice()
		s.Equal(dialled, p.types(byCaller, toSales))
		s.Contains(p.nobodyAnswers(), transferUnanswered)
		p.startsVoice()
		p.restartsVoice()
		s.Equal(dialled, p.speaks(toSales))
		s.Contains(p.nobodyAnswers(), transferSpent)
		s.Contains(p.isPrompted(toSales), transferSpent)

		p.stopsVoice()
		s.Contains(p.types(byCaller, toSales), transferSpent)
		p.startsVoice()
		s.Contains(p.speaks(toSales), transferSpent)
		s.Equal(3, p.phone.dialled())
	})
}

func (s *TransferLimitsSuite) TestATransferThatRingsAsVoiceStopsCountsAndHoldsBackTheNextOne() {
	s.onFakeClock(func() {
		p := s.opens()
		p.cutsARingingTransfer(toSales)

		s.Contains(p.nobodyAnswers(), transferUnanswered)
		s.Equal(dialled, p.speaks(toSales))
		s.Contains(p.nobodyAnswers(), transferSpent, "the transfer that rang as voice stopped was not counted")
	})
}

func (s *TransferLimitsSuite) TestAColdTransferAlsoWaitsForAPhoneThatMayStillRing() {
	s.onFakeClock(func() {
		s.opens().cutsARingingTransfer(toSupport)
	})
}

// Stopping voice cuts the transfer while it rings, so nobody failed to answer it and the caller does
// not have to speak again.
func (s *TransferLimitsSuite) TestATransferCutByAVoiceStopNeedsNoNewWordFromTheCaller() {
	s.onFakeClock(func() {
		p := s.opens()
		s.Equal(dialled, p.speaks(toSales))
		p.stopsVoice()
		time.Sleep(unansweredAfter + time.Second)

		s.Equal(dialled, p.isPrompted(toSales))
	})
}

func (s *TransferLimitsSuite) TestAnIntroductionCutByAVoiceStopCountsAndNeedsNoNewWordFromTheCaller() {
	for moment, joins := range map[string]func(*phoneSession){
		"while the person greets": (*phoneSession).personJoins,
		"over the introduction":   (*phoneSession).personIsIntroduced,
	} {
		s.Run(moment, func() {
			s.onFakeClock(func() {
				p := s.opens()
				s.Equal(dialled, p.speaks(toSales))
				joins(p)
				p.stopsVoice()

				s.Equal(dialled, p.isPrompted(toSales))
				s.Contains(p.nobodyAnswers(), transferUnanswered)
				p.startsVoice()
				s.Equal(dialled, p.speaks(toSales))
				s.Contains(p.nobodyAnswers(), transferSpent, "the introduction that was cut was not counted")
			})
		})
	}
}

func (s *TransferLimitsSuite) TestAnIntroductionCutBeforeAVoiceStopStillNeedsANewWordFromTheCaller() {
	s.onFakeClock(func() {
		p := s.opens()
		s.Equal(dialled, p.speaks(toSales))
		p.personIsIntroduced()
		p.Interrupt()
		time.Sleep(time.Second)
		p.stopsVoice()

		s.Contains(p.isPrompted(toSales), transferNotAsked)
		p.startsVoice()
		s.Equal(dialled, p.speaks(toSales))
	})
}

func (s *TransferLimitsSuite) TestTheCountOfCutIntroductionsGoesOnWhenVoiceRestarts() {
	s.onFakeClock(func() {
		p := s.opens()
		for range 3 {
			s.Equal(dialled, p.speaks(toSales))
			p.personIsIntroduced()
			p.Interrupt()
			time.Sleep(time.Second)
			p.restartsVoice()
		}

		s.Contains(p.speaks(toSales), transferSpent)
		s.Equal(3, p.phone.dialled())
	})
}

func (s *TransferLimitsSuite) TestTheLastTransferCutByAVoiceStopIsSaidToRingBeforeTheLimitIsTold() {
	s.onFakeClock(func() {
		p := s.opens()
		for range 3 {
			s.Equal(dialled, p.speaks(toSales))
			p.restartsVoice()
			s.Contains(p.speaks(toSales), transferRinging)
			time.Sleep(unansweredAfter + time.Second)
		}

		s.Contains(p.speaks(toSales), transferSpent)
	})
}

func (s *TransferLimitsSuite) TestTheCallerHasToSpeakAgainAfterAnUnansweredTransferWhenVoiceStops() {
	s.onFakeClock(func() {
		p := s.opens()
		s.Equal(dialled, p.speaks(toSales))
		s.Contains(p.nobodyAnswers(), transferUnanswered)

		p.stopsVoice()
		s.Contains(p.isPrompted(toSales), transferNotAsked)
		s.Equal(1, p.phone.dialled())

		p.startsVoice()
		s.Equal(dialled, p.speaks(toSales))
	})
}

// The written agent is still in its transfer when the caller speaks to the new voice agent.
func (s *TransferLimitsSuite) TestNoTransferStartsWhileTheAgentBeforeIsStillInOne() {
	s.onFakeClock(func() {
		p := s.opens()
		p.stopsVoice()
		p.phone.stuck = make(chan struct{})
		s.Equal(dialled, p.isPrompted(toSales))
		started := make(chan error, 1)
		go func() { started <- p.StartVoice(s.T().Context(), Call{}) }()
		synctest.Wait()
		time.Sleep(finishWithin)
		s.Require().Empty(started, "the agent before has already ended its transfer")

		s.Contains(p.speaks(toSales), transferInProgress)
		s.Contains(p.speaks(toSupport), transferInProgress)

		close(p.phone.stuck)
		s.Require().NoError(<-started)
		s.Contains(p.speaks(toSales), transferRinging)
		s.Equal(1, p.phone.dialled())
	})
}

func (s *TransferLimitsSuite) TestAnotherSessionHasItsOwnTransferLimits() {
	s.onFakeClock(func() {
		first := s.opens()
		for range 3 {
			s.Equal(dialled, first.speaks(toSales))
			first.nobodyAnswers()
		}
		s.Contains(first.speaks(toSales), transferSpent)

		s.Equal(dialled, s.opens().speaks(toSales))
	})
}

func (s *TransferLimitsSuite) TestAColdTransferIsStillDialledAfterVoiceRestartsPastTheLimit() {
	s.onFakeClock(func() {
		p := s.opens()
		for range 3 {
			s.Equal(dialled, p.speaks(toSales))
			p.nobodyAnswers()
		}
		p.restartsVoice()

		s.Equal(dialled, p.speaks(toSupport))
	})
}
