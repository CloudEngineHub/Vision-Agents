package session

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// whoModel answers who picked up a placed call: at once, or once released when gated.
type whoModel struct {
	mu       sync.Mutex
	answer   string
	asked    []string
	purposes []string
	gate     chan struct{}
}

func (w *whoModel) create(ctx context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	w.mu.Lock()
	w.asked = append(w.asked, params.Input[0].Content)
	w.purposes = append(w.purposes, params.Purpose)
	gate := w.gate
	w.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	w.mu.Lock()
	answer := w.answer
	w.mu.Unlock()
	script := llmtest.New(llm.StreamOptions{Provider: "stub", Model: "stub-llm"})
	script.OutputText(`{"answer": "` + answer + `"}`)
	script.Done()
	return script.Stream(), nil
}

// gated holds every answer until release is called, which answers answer.
func (w *whoModel) gated() (release func(answer string)) {
	gate := make(chan struct{})
	w.mu.Lock()
	w.gate = gate
	w.mu.Unlock()
	var once sync.Once
	return func(answer string) {
		once.Do(func() {
			w.mu.Lock()
			w.answer = answer
			w.mu.Unlock()
			close(gate)
		})
	}
}

func (w *whoModel) questions() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.asked...)
}

const (
	greeting       = "Hi, you have reached the front desk. Nobody can take your call right now, please leave a message after the tone."
	longAnswer     = "Good morning, this is the front desk of the dental clinic, how can I help you today?"
	machineMessage = "Hi, this is the dental clinic calling about your appointment."
)

// shortens sets a bound of the reader for one test.
func (s *SessionSuite) shortens(bound *time.Duration, to time.Duration) {
	was := *bound
	*bound = to
	s.T().Cleanup(func() { *bound = was })
}

// readsWhoPicksUp rings a caller on a placed call from the customer's own SIP trunk. The model
// answers answer when asked who picked up.
func (s *SessionSuite) readsWhoPicksUp(message, answer string) *Session {
	s.who = &whoModel{answer: answer}
	s.phones = s.telephonyFor(nil, nil)
	s.manages()
	spec := leavesVoicemail(message)
	spec.Phone.Vendor = phone.SIPTrunkVendor
	created := s.rings(spec, caller)
	s.settles(created)
	return created
}

// telephonyFor is a phone service whose only vendor, telnyx, is provider when one is given, with
// numbers read from db when one is given.
func (s *SessionSuite) telephonyFor(provider phone.Provider, db *store.Store) *phone.Service {
	config, err := phone.DefaultConfig()
	s.Require().NoError(err)
	for i := range config.Vendors {
		if config.Vendors[i].Vendor == "telnyx" {
			config.Vendors[i].Credentials = nil
		}
	}
	registry := phone.NewRegistry(config)
	if provider != nil {
		registry.Register("telnyx", func() (phone.Provider, error) { return provider, nil })
	}
	telephony, err := phone.NewService(phone.ServiceOptions{Registry: registry, Store: db, Logger: slog.New(slog.DiscardHandler)})
	s.Require().NoError(err)
	return telephony
}

// answeredTo reports whether the agent's model was asked to answer text.
func (s *SessionSuite) answeredTo(text string) bool {
	for _, request := range s.model.requests() {
		for _, message := range request.Input {
			if strings.Contains(message.Content+llm.TextOf(message.Parts), text) {
				return true
			}
		}
	}
	return false
}

func (s *SessionSuite) TestAGreetingTheModelCallsAMachineHearsTheMessageOnceItEnds() {
	s.shortens(&greetingQuiet, 4*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")

	s.callerSays(greeting)

	s.endedForVoicemail(created)
	s.Contains(s.saidText(), machineMessage)
	s.Require().Len(s.who.questions(), 1)
	s.Contains(s.who.questions()[0], greeting)
}

func (s *SessionSuite) TestTheMessageWaitsUntilTheMachineHasStoppedTalking() {
	s.shortens(&greetingQuiet, 8*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")

	s.callerSays(greeting)
	s.eventually(func() bool { return len(s.who.questions()) == 1 }, "the model was never asked")
	// The greeting goes on: each new word puts off the message.
	for _, more := range []string{"Or call our main line.", "We are open from nine to five.", "Thank you for calling."} {
		never(s.T(), func() bool { return slices.Contains(s.saidText(), machineMessage) }, 4*testTimeout, 5*time.Millisecond,
			"the message was said while the machine still talked")
		s.callerSays(more)
	}

	s.endedForVoicemail(created)
	s.Contains(s.saidText(), machineMessage)
}

func (s *SessionSuite) TestAMachineIsHungUpOnWithoutWaitingOutItsGreetingWhenThereIsNoMessage() {
	s.shortens(&greetingQuiet, time.Minute)
	created := s.readsWhoPicksUp("", "machine")

	s.callerSays(greeting)

	s.endedForVoicemail(created)
	s.NotContains(s.saidText(), machineMessage)
}

func (s *SessionSuite) TestAShortFirstAnswerIsAPersonWithNoModelAsked() {
	s.shortens(&machineReplyWait, time.Minute)
	s.shortens(&shortWait, 2*testTimeout)
	// Well past the short wait, so a slow run cannot let the bound decide first.
	s.shortens(&machineWait, 10*testTimeout)
	for _, answer := range []string{"Hello?", "Yes?", "Hi, who is this?", "¿Bueno?", "Allô, oui ?"} {
		s.Run(answer, func() {
			created := s.readsWhoPicksUp(machineMessage, "machine")
			s.who.gated()

			s.callerSays(answer)

			s.eventually(func() bool { return s.answeredTo(answer) }, "the agent did not answer at once")
			// Wait past machineWait: the short answer must already have settled the check as a person.
			never(s.T(), func() bool { return created.EndReason() != "" }, 2*machineWait, 5*time.Millisecond,
				"the short answer was not taken as a person")
			s.Empty(s.who.questions(), "a short answer was put to the model")
		})
	}
}

func (s *SessionSuite) TestTheFirstReplyWaitsForAModelThatAnswersInTime() {
	s.shortens(&machineReplyWait, time.Minute)
	s.readsWhoPicksUp(machineMessage, "human")
	release := s.who.gated()
	s.T().Cleanup(func() { release("human") })

	s.callerSays(longAnswer)
	s.eventually(func() bool { return len(s.who.questions()) == 1 }, "the model was never asked")

	never(s.T(), func() bool { return s.answeredTo(longAnswer) }, 4*testTimeout, 5*time.Millisecond,
		"the agent answered before the model said who picked up")
	release("human")
	s.eventually(func() bool { return s.answeredTo(longAnswer) }, "the agent never answered the person")
}

func (s *SessionSuite) TestASlowVerdictLetsTheFirstReplyGoAndAMachineStillGetsTheMessage() {
	s.shortens(&machineReplyWait, 2*testTimeout)
	s.shortens(&greetingQuiet, 4*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")
	release := s.who.gated()
	s.T().Cleanup(func() { release("machine") })

	s.callerSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent waited on the slow model past the bound")
	s.Require().NotEqual(Ended, created.State())
	release("machine")
	s.endedForVoicemail(created)
	s.Contains(s.saidText(), machineMessage)
}

func (s *SessionSuite) TestAPersonTheModelHearsCarriesOn() {
	s.shortens(&machineWait, 4*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "human")

	s.callerSays(longAnswer)

	s.eventually(func() bool { return s.answeredTo(longAnswer) }, "the agent never answered the person")
	// Check the end reason only: the reply to these words can still add to
	// what the voice is asked to say.
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"the call was ended")
}

// A caller who spoke and was never read as a machine is a person when the check runs out: one
// answer that could not tell, then silence, must not get the message.
func (s *SessionSuite) TestACallerTheModelCannotTellIsAPersonWhenTheCheckRunsOut() {
	s.shortens(&machineWait, 8*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "unsure")

	s.callerSays(longAnswer)
	s.eventually(func() bool { return len(s.who.questions()) == 1 }, "the model was never asked")

	never(s.T(), func() bool { return created.EndReason() != "" }, 2*machineWait, 5*time.Millisecond,
		"the caller was taken for a machine at the bound")
	s.NotContains(s.saidText(), machineMessage)
}

// A line where nobody said anything is still a machine when the check runs out.
func (s *SessionSuite) TestASilentLineTheRouterReadsIsAMachineWhenTheCheckRunsOut() {
	s.shortens(&machineWait, 8*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "unsure")

	s.endedForVoicemail(created)
	s.Contains(s.saidText(), machineMessage)
	s.Empty(s.who.questions())
}

// A person found another way ends the reading: the reader acts on no greeting after it.
func (s *SessionSuite) TestTheReaderStopsOnceAPersonWasFoundAnotherWay() {
	s.shortens(&greetingQuiet, 2*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")

	s.True(s.manager.Machine("acme", created.ID(), phone.MachineHuman))
	s.callerSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent never answered")
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"the reader acted after a person was found")
	s.Empty(s.who.questions())
}

func (s *SessionSuite) TestACallWhoseVendorCannotBeToldIsNotRead() {
	s.shortens(&greetingQuiet, 2*testTimeout)
	s.who = &whoModel{answer: "machine"}
	s.phones = s.telephonyFor(nil, nil) // no store: the number's vendor cannot be read
	s.manages()
	spec := leavesVoicemail(machineMessage)
	spec.Phone.Number = "+15550000300"
	created := s.rings(spec, caller)
	s.settles(created)

	s.callerSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent never answered")
	// Check the end reason only: the reply to these words can still add to
	// what the voice is asked to say.
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"the call was ended")
	s.Empty(s.who.questions(), "the router read a call whose vendor it could not tell")
}

// Only the phone caller's words are read: another participant who reads out a greeting does not
// make the call a machine.
func (s *SessionSuite) TestAnotherParticipantsWordsAreNotRead() {
	s.shortens(&greetingQuiet, 2*testTimeout)
	s.who = &whoModel{answer: "machine"}
	s.phones = s.telephonyFor(nil, nil)
	s.manages()
	spec := leavesVoicemail(machineMessage)
	spec.Phone.Vendor = phone.SIPTrunkVendor
	created := s.rings(spec, caller, visitor)
	s.settles(created)

	s.visitorSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent never answered")
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"another participant's words made the call a machine")
	s.Empty(s.who.questions())
}

// visitorSays has the visitor, who is not on the phone, say text to the agent.
func (s *SessionSuite) visitorSays(text string) {
	s.call().inbound <- agent.InboundAudio{Participant: visitor, Audio: audio.PcmData{Samples: make([]int16, 320), SampleRate: 16_000, Channels: 1}}
	s.ears.emitter.Send(stt.Transcript{Participant: visitor, Mode: stt.ModeFinal, Text: text, Language: "en", Confidence: 1})
}

func (s *SessionSuite) TestTwoAnswersThatCannotTellMakeTheCallerAPerson() {
	s.shortens(&machineWait, 8*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "unsure")

	s.callerSays(longAnswer)
	s.eventually(func() bool { return len(s.who.questions()) == 1 }, "the model was never asked")
	s.callerSays("I said, this is the front desk of the dental clinic, who is calling please?")
	s.eventually(func() bool { return len(s.who.questions()) == 2 }, "the model was not asked again")

	// If the check were still on past machineWait, the router would take the caller for a machine.
	never(s.T(), func() bool { return created.EndReason() != "" }, 2*machineWait, 5*time.Millisecond,
		"the caller was taken for a machine")
	s.Contains(s.who.questions()[1], longAnswer, "the second ask did not read the first words too")
}

func (s *SessionSuite) TestACallWhoseVendorReportsWhoPicksUpIsNotRead() {
	s.who = &whoModel{answer: "machine"}
	s.phones = s.telephonyFor(reporting{}, nil)
	s.manages()
	spec := leavesVoicemail(machineMessage)
	spec.Phone.Vendor = "telnyx"
	created := s.rings(spec, caller)
	s.settles(created)

	s.callerSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent never answered")
	// Check the end reason only: the reply to these words can still add to
	// what the voice is asked to say.
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"the call was ended")
	s.Empty(s.who.questions(), "the router read a call its vendor reports on")
}

// reporting is a vendor that posts who picked up its calls.
type reporting struct{ phone.Provider }

func (reporting) ReadMachine(string, []byte) (phone.MachineReport, error) {
	return phone.MachineReport{}, nil
}

// hearingOf waits until the session hears text from the phone caller. A test sees the words as
// they arrive, since Heard is sent only after the reader lets the turn go.
func (s *SessionSuite) hearingOf(events <-chan Event, text string) {
	deadline := time.After(settleFor)
	for {
		select {
		case event := <-events:
			if hearing, ok := event.(agent.Hearing); ok && hearing.Text == text {
				return
			}
		case <-deadline:
			s.FailNow("the session never heard " + text)
		}
	}
}

// A greeting that pauses after its first word settles that word as a turn of its own.
func (s *SessionSuite) TestAShortFirstAnswerTheCallerGoesOnFromIsReadByTheModel() {
	s.shortens(&shortWait, time.Minute)
	s.shortens(&greetingQuiet, 4*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")
	events := s.watches(created)

	s.callerSays("Hola,")
	s.hearingOf(events, "Hola,")
	// The first word settles as a turn of its own before the machine goes on.
	never(s.T(), func() bool { return created.State() == Ended }, 4*testTimeout, 5*time.Millisecond, "the call ended early")
	s.callerSays("no podemos atender su llamada, deje su mensaje después del tono.")

	s.endedForVoicemail(created)
	s.Contains(s.saidText(), machineMessage)
	s.Require().Len(s.who.questions(), 1)
	s.Contains(s.who.questions()[0], "Hola,")
}

func (s *SessionSuite) TestTheEndOfAGreetingCountsFromItsLastWordsNotFromTheVerdict() {
	s.shortens(&machineReplyWait, 2*testTimeout)
	s.shortens(&greetingQuiet, 20*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")
	release := s.who.gated()
	s.T().Cleanup(func() { release("machine") })

	s.callerSays(greeting)
	s.eventually(func() bool { return len(s.who.questions()) == 1 }, "the model was never asked")
	// The machine has been quiet for the whole of greetingQuiet when the model answers.
	never(s.T(), func() bool { return slices.Contains(s.saidText(), machineMessage) }, greetingQuiet, 5*time.Millisecond,
		"the message was said before the model answered")
	release("machine")

	s.Require().Eventually(func() bool { return slices.Contains(s.saidText(), machineMessage) }, 8*testTimeout, 5*time.Millisecond,
		"the greeting was waited out again after the verdict")
	s.endedForVoicemail(created)
}

func (s *SessionSuite) TestTheModelCallThatReadsWhoPickedUpIsNamed() {
	s.shortens(&greetingQuiet, 4*testTimeout)
	created := s.readsWhoPicksUp(machineMessage, "machine")

	s.callerSays(greeting)

	s.endedForVoicemail(created)
	s.Equal([]string{"voicemail"}, s.who.purposes)
}

func (s *SessionSuite) TestAHangUpVerdictCutsTheReplyStillBeingWritten() {
	s.shortens(&machineReplyWait, 2*testTimeout)
	s.gated = newGatedLLM()
	created := s.readsWhoPicksUp("", "machine")
	release := s.who.gated()
	s.T().Cleanup(func() { release("machine") })

	s.callerSays(greeting)
	select {
	case <-s.gated.entered:
	case <-time.After(settleFor):
		s.FailNow("the agent never started its reply")
	}
	release("machine")
	s.endedForVoicemail(created)
	s.gated.answers(1)

	never(s.T(), func() bool {
		for _, text := range s.saidText() {
			if strings.HasPrefix(text, "Answer to") {
				return true
			}
		}
		return false
	}, 8*testTimeout, 5*time.Millisecond, "the reply to the greeting was spoken after the hang-up")
}

// The flow controller rules on a turn seconds after its words were said. The greeting's end counts
// from the words, so that ruling does not start a new wait.
func (s *SessionSuite) TestTheEndOfAGreetingCountsFromItsWordsNotFromALateRuling() {
	s.shortens(&machineReplyWait, 2*testTimeout)
	s.shortens(&greetingQuiet, 20*testTimeout)
	s.flowGated = newGatedLLM()
	created := s.readsWhoPicksUp(machineMessage, "machine")

	s.callerSays(greeting)
	select {
	case <-s.flowGated.entered:
	case <-time.After(settleFor):
		s.FailNow("the flow controller was never asked")
	}
	never(s.T(), func() bool { return len(s.who.questions()) > 0 }, greetingQuiet, 5*time.Millisecond,
		"the model was asked before the turn was ruled on")
	s.flowGated.answers(1)

	s.Require().Eventually(func() bool { return slices.Contains(s.saidText(), machineMessage) }, 8*testTimeout, 5*time.Millisecond,
		"the greeting was waited out again from the late ruling")
	s.endedForVoicemail(created)
}

// MachineReaderSuite runs the reader alone, on a fake clock.
type MachineReaderSuite struct {
	suite.Suite
}

func TestMachineReaderSuite(t *testing.T) { suite.Run(t, new(MachineReaderSuite)) }

// A settled turn comes seconds after its words: after the verdict it must not put off the
// greeting's end, which counts from the words.
func (s *MachineReaderSuite) TestALateSettledTurnDoesNotPutOffTheGreetingsEnd() {
	synctest.Test(s.T(), func(t *testing.T) {
		ended := make(chan time.Time, 1)
		reader := &machineReader{
			read:          func(context.Context, string) (string, error) { return "machine", nil },
			tell:          func(phone.Machine) { ended <- time.Now() },
			logger:        slog.New(slog.DiscardHandler),
			ctx:           t.Context(),
			leavesMessage: true,
		}
		reader.hearing("l1")
		reader.heard(greeting, "l1")
		synctest.Wait()

		start := time.Now()
		reader.hearing("l2")
		time.Sleep(800 * time.Millisecond)
		reader.heard("after the tone", "l2")

		require.Equal(t, greetingQuiet, (<-ended).Sub(start))
	})
}

// A person who rings in is never read: only a placed call (one with a vendor call id) is.
func (s *SessionSuite) TestACallThatWasNotPlacedIsNotRead() {
	s.shortens(&greetingQuiet, 2*testTimeout)
	s.who = &whoModel{answer: "machine"}
	s.phones = s.telephonyFor(nil, nil)
	s.manages()
	spec := inbound()
	spec.Voicemail = &VoicemailPlan{Message: machineMessage}
	spec.Phone.Vendor = phone.SIPTrunkVendor
	created := s.rings(spec, caller)
	s.settles(created)

	s.callerSays(greeting)

	s.eventually(func() bool { return s.answeredTo(greeting) }, "the agent never answered")
	never(s.T(), func() bool { return created.EndReason() != "" }, 8*testTimeout, 5*time.Millisecond,
		"a call that was not placed was taken for a machine")
	s.Empty(s.who.questions(), "the router read a call that was not placed")
}
