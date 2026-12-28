package assemblyai

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
	"github.com/GetStream/Vision-Agents/acceleration/internal/tts"
)

// AssemblyAISuite feeds the provider server frames, exactly as the live socket sent them on
// 2026-12-24, without a network, and asserts the events that come out.
type AssemblyAISuite struct {
	suite.Suite
}

func TestAssemblyAISuite(t *testing.T) {
	suite.Run(t, new(AssemblyAISuite))
}

// opened is a provider whose session is open on a socket that is never written to, so the
// frames a test hands it are the only thing it hears.
func (s *AssemblyAISuite) opened() (*TTS, *connection) {
	provider, err := New(Options{APIKey: "key"})
	s.Require().NoError(err)
	source := &connection{readDone: make(chan struct{})}
	provider.started = true
	provider.current = source
	s.T().Cleanup(provider.emitter.Close)
	return provider, source
}

// flushed puts an utterance on the queue as if its text and Flush had gone out.
func (s *AssemblyAISuite) flushed(provider *TTS, id string) *utterance {
	current := newUtterance(id)
	close(current.announced)
	provider.queue = append(provider.queue, current)
	provider.unsettled = append(provider.unsettled, current)
	return current
}

// next is the next event, failing the test if none comes.
func (s *AssemblyAISuite) next(provider *TTS) tts.Event {
	select {
	case event := <-provider.Events():
		return event
	case <-time.After(2 * time.Second):
		s.FailNow("no event")
		return nil
	}
}

// quiet asserts nothing was emitted. handleMessage emits before it returns, so whatever it
// emitted is already buffered and nothing has to be waited for.
func (s *AssemblyAISuite) quiet(provider *TTS) {
	select {
	case event := <-provider.Events():
		s.FailNowf("unexpected event", "%#v", event)
	default:
	}
}

// audioFrame is an Audio frame carrying 1,920 samples, the size the server sent.
func audioFrame() serverMessage {
	return serverMessage{Type: eventAudio, Audio: pcmBase64(1_920)}
}

func (s *AssemblyAISuite) TestNewRefusesALanguageTheModelDoesNotSpeak() {
	_, err := New(Options{APIKey: "key", Language: "pl"})
	s.ErrorIs(err, ErrRefused)
}

func (s *AssemblyAISuite) TestNewRefusesAMixedCaseVoiceSuchAsAnotherVendorsID() {
	_, err := New(Options{APIKey: "key", VoiceID: "21m00Tcm4TlvDq8ikWAM"})
	s.ErrorIs(err, ErrRefused)
}

func (s *AssemblyAISuite) TestNewTakesALibrarySlugAndAUUIDInAnyCase() {
	for _, voice := range []string{"", "aai-montgomery", "B46BF325-F1E1-52CB-A84C-2B91C9C51CDD"} {
		_, err := New(Options{APIKey: "key", VoiceID: voice})
		s.NoError(err, voice)
	}
}

func (s *AssemblyAISuite) TestNewRefusesASampleRateTheSocketDoesNotOffer() {
	_, err := New(Options{APIKey: "key", SampleRate: 32_000})
	s.ErrorIs(err, ErrRefused)
}

func (s *AssemblyAISuite) TestNewRefusesAnHTTPURL() {
	_, err := New(Options{APIKey: "key", URL: "https://tts.us.assemblyai.com/v1/ws"})
	s.Error(err)
}

func (s *AssemblyAISuite) TestNewNeedsAKey() {
	s.T().Setenv(apiKeyEnvVar, "")
	_, err := New(Options{})
	s.Error(err)
}

func (s *AssemblyAISuite) TestALanguageIsSentAsTheNameTheSocketTakesWithItsRegionIgnored() {
	provider, err := New(Options{APIKey: "key", Language: "pt-BR"})
	s.Require().NoError(err)
	s.Contains(provider.endpoint(), "language=portuguese")

	provider, err = New(Options{APIKey: "key", Language: "yue"})
	s.Require().NoError(err)
	s.Contains(provider.endpoint(), "language=cantonese")
}

func (s *AssemblyAISuite) TestNoLanguageIsSentWhenNoneWasAsked() {
	provider, err := New(Options{APIKey: "key"})
	s.Require().NoError(err)
	s.NotContains(provider.endpoint(), "language=")
}

func (s *AssemblyAISuite) TestLongTextIsCutWithinTheLimitAndNeverInsideACharacter() {
	text := strings.Repeat("a", 1_999) + "中" + strings.Repeat("😀", 3)
	pieces := split(text, maxGenerateUnits)

	s.Equal(text, strings.Join(pieces, ""))
	for _, piece := range pieces {
		s.LessOrEqual(len(utf16.Encode([]rune(piece))), maxGenerateUnits)
	}
	s.Len(pieces, 2)
	s.Equal(strings.Repeat("a", 1_999)+"中", pieces[0])
}

func (s *AssemblyAISuite) TestShortTextIsOnePiece() {
	s.Equal([]string{"Hello."}, split("Hello.", maxGenerateUnits))
}

func (s *AssemblyAISuite) TestAudioBelongsToTheOldestUtteranceUntilItsFlushDone() {
	provider, source := s.opened()
	first := s.flushed(provider, "first")
	second := s.flushed(provider, "second")

	provider.handleMessage(source, audioFrame())
	chunk := s.next(provider).(tts.AudioChunk)
	s.Equal(first.tracker.ID, chunk.SynthesisID)
	s.Equal(DefaultSampleRate, chunk.Audio.SampleRate)

	provider.handleMessage(source, serverMessage{Type: eventFlushDone})
	complete := s.next(provider).(tts.SynthesisComplete)
	s.Equal("first", complete.SynthesisID)
	s.False(complete.Interrupted)
	s.InDelta(80.0, complete.AudioDurationMs, 0.01)

	provider.handleMessage(source, audioFrame())
	s.Equal(second.tracker.ID, s.next(provider).(tts.AudioChunk).SynthesisID)
}

func (s *AssemblyAISuite) TestFramesBetweenACancelAndItsAnswerBelongToNobody() {
	provider, source := s.opened()
	source.cancels = 1
	next := s.flushed(provider, "next")

	// What the server still sent for the cancelled request, before it said Cancelled.
	provider.handleMessage(source, audioFrame())
	provider.handleMessage(source, serverMessage{Type: eventFlushDone})
	s.quiet(provider)

	provider.handleMessage(source, serverMessage{Type: eventCancelled})
	provider.handleMessage(source, audioFrame())
	s.Equal(next.tracker.ID, s.next(provider).(tts.AudioChunk).SynthesisID)
	provider.handleMessage(source, serverMessage{Type: eventFlushDone})
	s.Equal("next", s.next(provider).(tts.SynthesisComplete).SynthesisID)
}

func (s *AssemblyAISuite) TestAudioWithNothingInFlightIsDropped() {
	provider, source := s.opened()
	provider.handleMessage(source, audioFrame())
	provider.handleMessage(source, serverMessage{Type: eventFlushDone})
	s.quiet(provider)
}

func (s *AssemblyAISuite) TestFramesFromAReplacedSocketAreIgnored() {
	provider, _ := s.opened()
	s.flushed(provider, "u1")
	stale := &connection{readDone: make(chan struct{})}

	provider.handleMessage(stale, audioFrame())
	provider.handleMessage(stale, serverMessage{Type: eventFlushDone})
	s.quiet(provider)
}

func (s *AssemblyAISuite) TestAnErrorFrameIsTheEndOfTheSessionAndNamesTheUtteranceInFlight() {
	provider, source := s.opened()
	s.flushed(provider, "u1")

	provider.handleMessage(source, serverMessage{
		Type:      eventError,
		ErrorCode: 3011,
		Error:     "audio backlog",
		ErrorType: "audio_backlog",
	})
	failure := s.next(provider).(tts.Error)
	s.True(failure.Fatal)
	s.Equal("u1", failure.SynthesisID)
	s.Contains(failure.Err.Error(), "3011")
	s.True(source.failed)
}

func (s *AssemblyAISuite) TestAFailureWithoutTextNamesItsType() {
	message := serverMessage{ErrorCode: 3009, ErrorType: "rate_limited"}
	s.Equal("rate_limited (code 3009)", message.failure())
}

func (s *AssemblyAISuite) TestARenewalBacksOffAndWaitsAtLeastAsLongAsTheRefusalAsks() {
	cases := []struct {
		name                 string
		previous, retryAfter time.Duration
		wait, backoff        time.Duration
	}{
		{"first failure", 0, 0, 15 * time.Second, 15 * time.Second},
		{"doubled", 15 * time.Second, 0, 30 * time.Second, 30 * time.Second},
		{"retry_after_seconds longer than the backoff", 15 * time.Second, 40 * time.Second, 40 * time.Second, 30 * time.Second},
		{"retry_after_seconds shorter than the backoff", 15 * time.Second, 5 * time.Second, 30 * time.Second, 30 * time.Second},
		{"retry_after_seconds past the expiry is not cut short", 0, 10 * time.Minute, 10 * time.Minute, 15 * time.Second},
	}
	for _, c := range cases {
		wait, backoff := renewalWait(c.previous, c.retryAfter)
		s.Equal(c.wait, wait, c.name)
		s.Equal(c.backoff, backoff, c.name)
	}
}

func (s *AssemblyAISuite) TestTheWaitARefusalAsksForIsRead() {
	refused := stack.Wrap(refusal{message: serverMessage{Type: eventError, ErrorType: "rate_limited", RetryAfterSeconds: 2.5}})
	s.Equal(2500*time.Millisecond, retryAfter(fmt.Errorf("dial: %w", refused)))
	s.Zero(retryAfter(errors.New("assemblyai: dial: refused")))
}

func (s *AssemblyAISuite) TestASecondErrorFrameOnAFailedSocketIsNotReportedAgain() {
	provider, source := s.opened()
	source.failed = true
	provider.handleMessage(source, serverMessage{Type: eventError, ErrorCode: 3011, Error: "Audio backlog", ErrorType: "audio_backlog"})
	s.quiet(provider)
}
