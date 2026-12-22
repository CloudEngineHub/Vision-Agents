package deepgram

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	msginterfaces "github.com/deepgram/deepgram-go-sdk/v3/pkg/api/listen/v2/websocket/interfaces"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

type DeepgramSuite struct {
	suite.Suite
}

func TestDeepgramSuite(t *testing.T) {
	suite.Run(t, new(DeepgramSuite))
}

// newSTT returns a provider that is wired up but never connected, so the event mapping
// can be exercised without touching the network.
func (s *DeepgramSuite) newSTT(options Options) *STT {
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	provider, err := New(options)
	s.Require().NoError(err)
	return provider
}

// drain collects the events emitted so far without blocking on an empty channel.
func (s *DeepgramSuite) drain(provider *STT) []stt.Event {
	var events []stt.Event
	for {
		select {
		case event := <-provider.Events():
			events = append(events, event)
		default:
			return events
		}
	}
}

// newPrerecorded returns a batch transcriber that is never called, so the query it builds
// can be read without touching the network.
func (s *DeepgramSuite) newPrerecorded(options PrerecordedOptions) *Prerecorded {
	if options.APIKey == "" {
		options.APIKey = "test-key"
	}
	transcriber, err := NewPrerecorded(options)
	s.Require().NoError(err)
	return transcriber
}

func (s *DeepgramSuite) TestTheBatchQueryAsksToMaskProfanity() {
	query := s.newPrerecorded(PrerecordedOptions{}).query(stt.Recording{
		URL:             "https://example.test/call.wav",
		ProfanityFilter: true,
	})

	s.Equal("true", query.Get("profanity_filter"))
}

func (s *DeepgramSuite) TestTheBatchQueryAsksToKeepFillerWords() {
	query := s.newPrerecorded(PrerecordedOptions{}).query(stt.Recording{
		URL:         "https://example.test/call.wav",
		FillerWords: true,
	})

	s.Equal("true", query.Get("filler_words"),
		"nova strips uh and um unless told otherwise, so verbatim is asked for")
}

func (s *DeepgramSuite) TestTheBatchQuerySaysNothingAboutWhatWasNotAsked() {
	query := s.newPrerecorded(PrerecordedOptions{}).query(stt.Recording{
		URL: "https://example.test/call.wav",
	})

	s.Empty(query.Get("profanity_filter"))
	s.Empty(query.Get("filler_words"))
	s.Empty(query.Get("mip_opt_out"))
}

func (s *DeepgramSuite) TestTheBatchQueryOptsOutOfModelImprovement() {
	query := s.newPrerecorded(PrerecordedOptions{MipOptOut: true}).query(stt.Recording{
		URL: "https://example.test/call.wav",
	})

	s.Equal("true", query.Get("mip_opt_out"),
		"this is what makes the no-training declaration in router.yaml true")
}

func (s *DeepgramSuite) TestFluxOptsOutOfModelImprovement() {
	// Flux takes it as a connection parameter rather than a query string, so the only
	// place it can be read before connecting is the options the session was built with.
	s.True(s.newSTT(Options{MipOptOut: true}).options.MipOptOut)
}

func (s *DeepgramSuite) TestNewRequiresAPIKey() {
	s.T().Setenv("DEEPGRAM_API_KEY", "")

	_, err := New(Options{})
	s.ErrorContains(err, "api key is required")
}

func (s *DeepgramSuite) TestNewFallsBackToEnvAPIKey() {
	s.T().Setenv("DEEPGRAM_API_KEY", "from-env")

	provider, err := New(Options{})
	s.Require().NoError(err)
	s.Equal("from-env", provider.options.APIKey)
}

func (s *DeepgramSuite) TestNewDefaultsToEnglishFluxModel() {
	s.Equal(DefaultModel, s.newSTT(Options{}).Model())
}

func (s *DeepgramSuite) TestNewRejectsLanguageHintsOnEnglishModel() {
	_, err := New(Options{APIKey: "k", LanguageHints: []string{"en", "es"}})
	s.ErrorContains(err, "language hints require model flux-general-multi")
}

func (s *DeepgramSuite) TestNewAcceptsLanguageHintsOnMultilingualModel() {
	provider := s.newSTT(Options{Model: MultilingualModel, LanguageHints: []string{"en", "es"}})
	s.Equal(MultilingualModel, provider.Model())
}

func (s *DeepgramSuite) TestNewAcceptsLanguageHintsOnVersionedMultilingualModels() {
	v15 := s.newSTT(Options{Model: MultilingualV1_5Model, LanguageHints: []string{"en", "es"}})
	s.Equal(MultilingualV1_5Model, v15.Model())

	v10 := s.newSTT(Options{Model: MultilingualV1_0Model, LanguageHints: []string{"en", "fr"}})
	s.Equal(MultilingualV1_0Model, v10.Model())
}

func (s *DeepgramSuite) TestNewRejectsLanguageHintsOnVersionedEnglishModels() {
	_, err := New(Options{APIKey: "k", Model: EnglishV1_5Model, LanguageHints: []string{"en", "es"}})
	s.ErrorContains(err, "language hints require model flux-general-multi")
}

func (s *DeepgramSuite) TestNewTranslatesRouterLanguageCodesForFlux() {
	provider := s.newSTT(Options{
		Model:         MultilingualV1_5Model,
		LanguageHints: []string{"zh", "YUE", " fil ", "zh-TW", "nl-BE", "en", "  "},
	})
	s.Equal([]string{"zh-CN", "zh-HK", "tl", "zh-TW", "nl-BE", "en"}, provider.options.LanguageHints)
}

func (s *DeepgramSuite) TestIsMultilingualModelRecognizesAliasesAndVersionedReleases() {
	s.True(IsMultilingualModel(MultilingualModel))
	s.True(IsMultilingualModel(MultilingualV1_0Model))
	s.True(IsMultilingualModel(MultilingualV1_5Model))
	s.False(IsMultilingualModel(DefaultModel))
	s.False(IsMultilingualModel(EnglishV1_0Model))
	s.False(IsMultilingualModel(EnglishV1_5Model))
}

func (s *DeepgramSuite) TestPerWordLanguageIsCarriedOnTranscriptWords() {
	provider := s.newSTT(Options{Model: MultilingualV1_5Model})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "hola my friend",
		Languages:  []string{"en", "es"},
		Words: []msginterfaces.TurnWord{
			{Word: "hola", Confidence: 0.98, Language: "es"},
			{Word: "my", Confidence: 0.99, Language: "en"},
			{Word: "friend", Confidence: 0.97, Language: "en"},
		},
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)
	transcript := events[0].(stt.Transcript)
	s.Equal("en", transcript.Language)
	s.Equal([]stt.Word{
		{Text: "hola", Confidence: 0.98, Language: "es"},
		{Text: "my", Confidence: 0.99, Language: "en"},
		{Text: "friend", Confidence: 0.97, Language: "en"},
	}, transcript.Words)
}

func (s *DeepgramSuite) TestPrimaryLanguageFallsBackToMostFrequentWordLanguage() {
	provider := s.newSTT(Options{Model: MultilingualV1_5Model})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "okay gracias amigo",
		Words: []msginterfaces.TurnWord{
			{Word: "okay", Confidence: 0.95, Language: "en"},
			{Word: "gracias", Confidence: 0.98, Language: "es"},
			{Word: "amigo", Confidence: 0.99, Language: "es"},
		},
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)
	s.Equal("es", events[0].(stt.Transcript).Language)
}

func (s *DeepgramSuite) TestTurnLanguageSkipsEmptyEntriesAndBreaksTiesByFirstAppearance() {
	s.Equal("es", turnLanguage([]string{"", "es"}, nil), "leading empty language entries must be skipped")
	s.Equal("es", turnLanguage([]string{""}, []msginterfaces.TurnWord{{Word: "hola", Language: "es"}}),
		"empty top-level languages fall back to per-word language")
	s.Equal("fr", turnLanguage(nil, []msginterfaces.TurnWord{
		{Word: "bonjour", Language: "fr"},
		{Word: "hola", Language: "es"},
		{Word: "amigo", Language: "es"},
		{Word: "merci", Language: "fr"},
	}), "ties must break by first appearance rather than first to reach the winning count")
}

func (s *DeepgramSuite) TestConnectedCallbackHandlesModelInfoFromFlux15() {
	provider := s.newSTT(Options{Model: EnglishV1_5Model})
	cb := &callbacks{stt: provider}

	s.Require().NoError(cb.Connected(&msginterfaces.ConnectedResponse{
		RequestID: "req-1",
		ModelInfo: []msginterfaces.FluxModelInfo{{UUID: "uuid-1", Name: EnglishV1_5Model}},
	}))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	connected, ok := events[0].(stt.Connected)
	s.Require().True(ok)
	s.Equal(EnglishV1_5Model, connected.Model)
}

func (s *DeepgramSuite) TestProviderIsReported() {
	provider := s.newSTT(Options{})
	s.Equal(ProviderName, provider.Provider())
}

func (s *DeepgramSuite) TestStartOfTurnProducesAReplacementTranscript() {
	provider := s.newSTT(Options{})
	speaker := stt.Participant{ID: "p1", UserID: "u1"}
	provider.participant = speaker

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		Transcript: "  wait  ",
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)
	transcript, ok := events[0].(stt.Transcript)
	s.Require().True(ok)
	s.Equal("wait", transcript.Text)
	s.Equal(stt.ModeReplacement, transcript.Mode)
	s.Equal(int64(1), transcript.Utterance)
	s.Equal(speaker, transcript.Participant)
}

func (s *DeepgramSuite) TestStartOfTurnDoesNotEmitAnEmptyTranscript() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType: msginterfaces.TurnEventStartOfTurn,
	})

	s.Empty(s.drain(provider))
}

func (s *DeepgramSuite) TestOneRunOfSpeechKeepsOneUtteranceNumber() {
	// Flux revises the same words many times over, and whoever is deciding when to answer
	// has to be able to tell that from the speaker saying them again.
	provider := s.newSTT(Options{})

	for range 3 {
		provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
			EventType:  msginterfaces.TurnEventUpdate,
			Transcript: "hey",
		})
	}
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "Hey.",
	})

	for _, event := range s.drain(provider) {
		transcript, ok := event.(stt.Transcript)
		s.Require().True(ok)
		s.Equal(int64(1), transcript.Utterance)
	}
}

func (s *DeepgramSuite) TestASecondRunOfSpeechIsNumberedApartFromTheFirst() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		Transcript: "hey",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "Hey.",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType: msginterfaces.TurnEventStartOfTurn,
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		Transcript: "hey",
	})

	events := s.drain(provider)
	s.Require().Len(events, 3)
	s.Equal(int64(1), events[0].(stt.Transcript).Utterance)
	s.Equal(int64(1), events[1].(stt.Transcript).Utterance,
		"the end of a run belongs to the run it ends")
	s.Equal(int64(2), events[2].(stt.Transcript).Utterance,
		"an end followed by a start is one boundary, not two")
}

func (s *DeepgramSuite) TestStartUpdateAndFinalShareTheNextUtteranceNumber() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "first",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		Transcript: "second",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		Transcript: "second thought",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "Second thought.",
	})

	events := s.drain(provider)
	s.Require().Len(events, 4)
	s.Equal(int64(1), events[0].(stt.Transcript).Utterance)
	for _, event := range events[1:] {
		s.Equal(int64(2), event.(stt.Transcript).Utterance)
	}
	s.Equal(stt.ModeReplacement, events[1].(stt.Transcript).Mode)
	s.Equal(stt.ModeReplacement, events[2].(stt.Transcript).Mode)
	s.Equal(stt.ModeFinal, events[3].(stt.Transcript).Mode)
}

func (s *DeepgramSuite) TestAResumedTurnStaysTheSameUtterance() {
	// Flux revokes an eager end of turn when the speaker was only pausing, and what
	// follows is the same sentence carrying on rather than a new one.
	provider := s.newSTT(Options{EagerEotThreshold: 0.5})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEagerEndOfTurn,
		Transcript: "book a table",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{EventType: msginterfaces.TurnEventTurnResumed})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		Transcript: "book a table for four",
	})

	events := s.drain(provider)
	s.Require().Len(events, 2)
	s.Equal(int64(1), events[0].(stt.Transcript).Utterance)
	s.Equal(int64(1), events[1].(stt.Transcript).Utterance)
}

func (s *DeepgramSuite) TestUpdateProducesAReplacementTranscript() {
	provider := s.newSTT(Options{})
	speaker := stt.Participant{ID: "p1", UserID: "u1"}
	provider.participant = speaker

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:           msginterfaces.TurnEventUpdate,
		Transcript:          "  hello wor  ",
		EndOfTurnConfidence: 0.4,
		AudioWindowStart:    1.0,
		AudioWindowEnd:      2.5,
		Languages:           []string{"en"},
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)
	transcript, ok := events[0].(stt.Transcript)
	s.Require().True(ok)

	s.Equal("hello wor", transcript.Text, "surrounding whitespace should be trimmed")
	s.Equal(stt.ModeReplacement, transcript.Mode, "Flux updates replace rather than append")
	s.False(transcript.Final())
	s.Equal(speaker, transcript.Participant)
	s.Equal("en", transcript.Language)
	s.Equal(ProviderName, transcript.Provider)
	s.Equal(DefaultModel, transcript.Model)
	s.InDelta(1500.0, transcript.AudioDurationMs, 0.001, "audio window is reported in seconds")
}

func (s *DeepgramSuite) TestEndOfTurnProducesAFinalTranscript() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:           msginterfaces.TurnEventEndOfTurn,
		Transcript:          "hello world",
		EndOfTurnConfidence: 0.95,
		AudioWindowStart:    0,
		AudioWindowEnd:      2,
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)

	transcript, ok := events[0].(stt.Transcript)
	s.Require().True(ok)
	s.Equal("hello world", transcript.Text)
	s.True(transcript.Final())
	s.InDelta(2000.0, transcript.AudioDurationMs, 0.001)
}

func (s *DeepgramSuite) TestEagerEndOfTurnStaysAReplacementTranscript() {
	provider := s.newSTT(Options{EagerEotThreshold: 0.5})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEagerEndOfTurn,
		Transcript: "hello world",
	})

	events := s.drain(provider)
	s.Require().Len(events, 1)

	transcript, ok := events[0].(stt.Transcript)
	s.Require().True(ok)
	s.False(transcript.Final(), "an eager end of turn can still be revoked")
	s.Equal(stt.ModeReplacement, transcript.Mode)
}

func (s *DeepgramSuite) TestTurnResumedDoesNotEnterTheSharedContract() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{EventType: msginterfaces.TurnEventTurnResumed})

	s.Empty(s.drain(provider))
}

func (s *DeepgramSuite) TestEmptyTranscriptsAreNotEmitted() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		Transcript: "   ",
	})

	s.Empty(s.drain(provider), "whitespace-only transcripts carry no information")
}

func (s *DeepgramSuite) TestEndOfTurnWithoutTextEmitsNothing() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		Transcript: "",
	})

	s.Empty(s.drain(provider))
}

func (s *DeepgramSuite) TestProcessAudioRejectsWrongAudioFormat() {
	provider := s.newSTT(Options{})

	err := provider.ProcessAudio(stt.PcmData{SampleRate: 48000, Channels: 1}, stt.Participant{})
	s.ErrorContains(err, "sample rate must be 16000")
}

func (s *DeepgramSuite) TestProcessAudioFailsBeforeStart() {
	provider := s.newSTT(Options{})

	err := provider.ProcessAudio(stt.PcmData{SampleRate: stt.SampleRate, Channels: 1}, stt.Participant{})
	s.ErrorContains(err, "not started")
}

func (s *DeepgramSuite) TestProcessAudioFailsAfterClose() {
	provider := s.newSTT(Options{})
	s.Require().NoError(provider.Close())

	err := provider.ProcessAudio(stt.PcmData{SampleRate: stt.SampleRate, Channels: 1}, stt.Participant{})
	s.ErrorContains(err, "session closed")
}

func (s *DeepgramSuite) TestCloseIsIdempotentAndClosesEvents() {
	provider := s.newSTT(Options{})

	s.Require().NoError(provider.Close())
	s.Require().NoError(provider.Close())

	_, open := <-provider.Events()
	s.False(open, "closing the session should close the event channel")
}

func (s *DeepgramSuite) TestTransportErrorsAreReported() {
	provider := s.newSTT(Options{})
	handler := &callbacks{stt: provider}

	s.Require().NoError(handler.Error(&msginterfaces.ErrorResponse{ErrCode: "NET-0001", ErrMsg: "socket died"}))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	failure, ok := events[0].(stt.Error)
	s.Require().True(ok)
	s.ErrorContains(failure.Err, "socket died")
}

func (s *DeepgramSuite) TestAFatalErrorFromFluxIsAFailureOfTheProvider() {
	provider := s.newSTT(Options{})
	handler := &callbacks{stt: provider}

	s.Require().NoError(handler.FatalError(&msginterfaces.FatalErrorResponse{Code: "INTERNAL", Description: "flux is down"}))

	events := s.drain(provider)
	s.Require().Len(events, 1)
	failure, ok := events[0].(stt.Error)
	s.Require().True(ok)
	s.EqualError(failure.Err, "INTERNAL: flux is down")
	_, fromProvider := errors.AsType[*providerfailure.Error](failure.Err)
	s.True(fromProvider, "a failure that Flux sent is the provider's, not the router's")
}

func (s *DeepgramSuite) TestTeardownErrorsAreNotReportedAsFailures() {
	provider := s.newSTT(Options{})
	handler := &callbacks{stt: provider}

	// Close, then deliver the read error that closing the socket provokes.
	provider.mu.Lock()
	provider.closed = true
	provider.mu.Unlock()

	s.Require().NoError(handler.Error(&msginterfaces.ErrorResponse{ErrCode: "NET-0001", ErrMsg: "connection closed"}))

	s.Empty(s.drain(provider), "our own teardown should not be billed as a failed request")
}

func (s *DeepgramSuite) TestUpdateBeforeStartOfTurnWithSameTurnIndexKeepsOneUtterance() {
	// Live Deepgram Flux streams Update before StartOfTurn with the same turn_index.
	// Advancing the utterance on StartOfTurn splits the first word into its own run,
	// causing audiofloor to concatenate them ("My My phone number...", "Two Tell me...").
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		TurnIndex:  0,
		Transcript: "Two",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		TurnIndex:  0,
		Transcript: "Tell me",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventEndOfTurn,
		TurnIndex:  0,
		Transcript: "Tell me a story.",
	})

	events := s.drain(provider)
	s.Require().Len(events, 3)
	for i, event := range events {
		transcript, ok := event.(stt.Transcript)
		s.Require().True(ok)
		s.Equal(int64(1), transcript.Utterance, "event %d belongs to turn_index 0", i)
	}
	s.Equal(stt.ModeFinal, events[2].(stt.Transcript).Mode)
}

func (s *DeepgramSuite) TestNewTurnIndexStartsNewUtteranceWithoutEndOfTurn() {
	provider := s.newSTT(Options{})

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventUpdate,
		TurnIndex:  0,
		Transcript: "first",
	})
	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		TurnIndex:  1,
		Transcript: "second",
	})

	events := s.drain(provider)
	s.Require().Len(events, 2)
	s.Equal(int64(1), events[0].(stt.Transcript).Utterance)
	s.Equal(int64(2), events[1].(stt.Transcript).Utterance)
}

func (s *DeepgramSuite) TestUnexpectedCloseEmitsUncleanDisconnectAndResetsTurnIndex() {
	provider := s.newSTT(Options{})
	cb := &callbacks{stt: provider}

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		TurnIndex:  0,
		Transcript: "before drop",
	})
	_ = s.drain(provider)

	// Remote socket close while the caller did not call Close() must emit Clean: false so
	// Agent drops the dead listener instead of staying deaf, and reset turn tracking so a
	// fresh session's turn_index 0 increments Utterance.
	s.Require().NoError(cb.Close(&msginterfaces.CloseResponse{}))
	events := s.drain(provider)
	s.Require().Len(events, 1)
	disc, ok := events[0].(stt.Disconnected)
	s.Require().True(ok)
	s.False(disc.Clean, "unexpected remote close must not be marked Clean")

	provider.handleTurnInfo(&msginterfaces.TurnInfoResponse{
		EventType:  msginterfaces.TurnEventStartOfTurn,
		TurnIndex:  0,
		Transcript: "after reconnect",
	})
	after := s.drain(provider)
	s.Require().Len(after, 1)
	s.Equal(int64(2), after[0].(stt.Transcript).Utterance, "turn_index 0 after close must start a new utterance")
}

func (s *DeepgramSuite) TestSatisfiesSTTInterface() {
	var _ stt.STT = s.newSTT(Options{})
}

// Defect: a failed transcription job says that the router failed when Deepgram refused the audio.
func (s *DeepgramSuite) TestARefusalOfTheBatchEndpointIsAFailureOfTheVendor() {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"err_code":"INTERNAL"}`))
	}))
	defer refusing.Close()
	prerecorded, err := NewPrerecorded(PrerecordedOptions{APIKey: "test-key", BaseURL: refusing.URL})
	s.Require().NoError(err)

	_, err = prerecorded.Transcribe(s.T().Context(), stt.Recording{Audio: []byte("RIFF\x00\x00\x00\x00WAVE")})

	_, vendor := errors.AsType[*providerfailure.Error](err)
	s.True(vendor, "the error is %v", err)
}

func (s *DeepgramSuite) TestTeardownCloseCallbackDoesNotDeadlockOnFullEventsBuffer() {
	provider := s.newSTT(Options{})
	cb := &callbacks{stt: provider}

	for range 64 {
		provider.emitter.Send(stt.Transcript{Text: "fill", Mode: stt.ModeReplacement})
	}
	provider.mu.Lock()
	provider.closed = true
	provider.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		done <- cb.Close(&msginterfaces.CloseResponse{})
	}()
	select {
	case err := <-done:
		s.Require().NoError(err)
	case <-time.After(2 * time.Second):
		s.FailNow("teardown Close callback deadlocked on full Events buffer")
	}
}

func (s *DeepgramSuite) TestTransportErrorFallsBackToDescriptionWhenErrMsgEmpty() {
	provider := s.newSTT(Options{})
	cb := &callbacks{stt: provider}

	s.Require().NoError(cb.Error(&msginterfaces.ErrorResponse{
		ErrCode:     "NET-0002",
		Description: "upstream reset",
	}))
	events := s.drain(provider)
	s.Require().Len(events, 1)
	failure, ok := events[0].(stt.Error)
	s.Require().True(ok)
	s.EqualError(failure.Err, "NET-0002: upstream reset")
}
