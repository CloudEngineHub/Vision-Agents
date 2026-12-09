package session

import (
	"errors"
	"fmt"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	persistent "github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/streamapp"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// callerMistakeEnds is every kind of mistake a caller can make that a Create is refused for, with the
// reason its end is counted under. A kind that has a reason of its own keeps it: all of them are the
// customer's.
var callerMistakeEnds = []struct {
	err    error
	reason EndReason
}{
	{ErrInvalid, EndCreateConfigRefused},
	{persistent.ErrInvalid, EndCreateConfigRefused},
	{agent.ErrInvalid, EndCreateConfigRefused},
	{harness.ErrInvalid, EndCreateConfigRefused},
	{routing.ErrModelNotAllowed, EndCreateConfigRefused},
	{ErrNoStreamApp, EndCreateConfigRefused},
	{ErrAppStreamKeysRejected, EndCreateConfigRefused},
	{ErrConversationReadOnly, EndCreateConfigRefused},
	{ErrConversationElsewhere, EndCreateConfigRefused},
	{ErrMemoryRegion, EndCreateConfigRefused},
	{streamapp.ErrStreamAppMoved, EndCreateConfigRefused},
	{streamapp.ErrReadOnly, EndCreateConfigRefused},
	{persistent.ErrResponseRunning, EndCreateConfigRefused},
	{persistent.ErrCommandNotFound, EndCreateConfigRefused},
	{sts.ErrNoText, EndCreateConfigRefused},
	{sts.ErrNoImages, EndCreateConfigRefused},
	{sts.ErrNoTools, EndCreateConfigRefused},
	{sts.ErrInstructionsFixed, EndCreateConfigRefused},
	{sts.ErrToolsFixed, EndCreateConfigRefused},
	{sts.ErrNoCallUpdates, EndCreateConfigRefused},
	{tts.ErrIDSpoken, EndCreateConfigRefused},
	{persistent.RefusedRead("conversation belongs to another"), EndCreateConfigRefused},
	{routing.Refused(errors.New("unknown voice: nova-x")), EndCreateConfigRefused},
	{agent.ErrNoVideo, EndCreateNoVideo},
	{ErrNoAgentChannelType, EndCreateNoChannelType},
	{ErrUnsafeAgentChannelType, EndCreateNoChannelType},
}

func (s *SessionSuite) TestEveryCallerMistakeIsInTheTableOfCreatesItRefuses() {
	// Catches a mistake added to callerMistakes with no check that a Create it refuses is the
	// customer's, since the table below is what proves it.
	for _, mistake := range callerMistakes {
		covered := false
		for _, row := range callerMistakeEnds {
			covered = covered || errors.Is(row.err, mistake)
		}
		s.True(covered, "%v is not in callerMistakeEnds", mistake)
	}
}

func (s *SessionSuite) TestACreateRefusedForACallersMistakeEndsAsTheCustomers() {
	// Catches a request the router refused with a 400 counted as a failure of the router's own,
	// which pages on-call, whichever kind of mistake it was and however deep it is wrapped.
	for _, row := range callerMistakeEnds {
		failure := fmt.Errorf("session: open the voice model: %w", row.err)
		s.Equal(row.reason, createFailure(failure), "%v", row.err)
		info, _ := row.reason.Info()
		s.Equal(FaultCustomerConfig, info.Fault, "%v", row.err)
	}
}

func (s *SessionSuite) TestACreateRefusedForACallersMistakeIsCountedAsARefusedCreate() {
	// Catches the end of a real Create that fails with a mistake of the caller's counted under
	// create_failed (fault router), the series the session success rate and its alert read.
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()
	before := s.allEnds()

	// A guardrail screens what a caller says before the model answers, which a speech-to-speech model never waits for.
	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency", Guardrail: "no refunds"})
	s.Require().ErrorIs(err, ErrInvalid)

	s.endedOnce(before, EndCreateConfigRefused)
}

// A spec with no origin is refused, so a new path cannot be taken for the backend and get every feature.
func (s *SessionSuite) TestASessionWithNoOriginIsRefused() {
	s.manages()

	_, err := s.manager.Create(s.ctx, Spec{CustomerID: "acme", Text: true, CallerKind: auth.KindGuest})

	s.Require().ErrorIs(err, errNoOrigin)
	s.Empty(s.manager.List(Owner{CustomerID: "acme", Kind: auth.KindServer}), "no session was opened")
}

func (s *SessionSuite) TestASpeechToSpeechAgentWithItsGuardrailSwitchedOffStarts() {
	// Catches a guardrail.md that says enabled: false refusing a speech-to-speech agent as if
	// it screened, which every new agent's would.
	s.speech = func() (sts.STS, error) { return &openSpeech{emitter: sts.NewEmitter(sts.EmitterBuffer)}, nil }
	s.manages()

	created, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend,

		CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency",
		Guardrail: "---\nenabled: false\n---\nno refunds",
	})
	s.Require().NoError(err)
	s.Require().NoError(created.Close())
}

func (s *SessionSuite) TestACreateThatFailedForTheRoutersReasonsIsStillACreateFailed() {
	// Catches the caller's-mistake rule applied to every failure: a spend check that could not be
	// made, a model that failed on its own and an error that says nothing are the router's.
	for name, failure := range map[string]error{
		"spend not shared": fmt.Errorf("policy: %w", policy.ErrSpendCheckUnavailable),
		"an unnamed error": errors.New("connection reset by peer"),
		"playback full":    agent.ErrPlaybackFull,
		// A failure that is the router's stays its own even when the error also wraps a caller's mistake.
		"spend check beside a mistake":           errors.Join(fmt.Errorf("x: %w", ErrInvalid), fmt.Errorf("policy: %w", policy.ErrSpendCheckUnavailable)),
		"playback full beside a refused model":   errors.Join(routing.Refused(errors.New("unknown voice")), agent.ErrPlaybackFull),
		"spend check beside a model not allowed": fmt.Errorf("%w: %w", routing.ErrModelNotAllowed, policy.ErrSpendCheckUnavailable),
	} {
		s.Equal(EndCreateFailed, createFailure(failure), name)
	}

	s.speech = func() (sts.STS, error) { return nil, fmt.Errorf("policy: %w", policy.ErrSpendCheckUnavailable) }
	s.manages()
	before := s.allEnds()

	_, err := s.manager.Create(s.ctx, Spec{Origin: OriginBackend, CallID: "call-1", CustomerID: "acme", STSTarget: "en-low-latency"})
	s.Require().ErrorIs(err, policy.ErrSpendCheckUnavailable)

	s.endedOnce(before, EndCreateFailed)
}
