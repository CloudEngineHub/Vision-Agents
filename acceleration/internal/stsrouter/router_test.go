package stsrouter

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/gorilla/websocket"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// stubSTS stands in for a real provider so a session can be driven without credentials.
type stubSTS struct {
	emitter      *sts.Emitter
	capabilities sts.Capabilities
	heard        []sts.PcmData
	typed        []string
	answers      []string
	interrupts   []int
	closed       bool
}

func newStubSTS() *stubSTS {
	return &stubSTS{emitter: sts.NewEmitter(sts.EmitterBuffer), capabilities: sts.Capabilities{Text: true, Tools: true}}
}

func (s *stubSTS) Start(context.Context) error { return nil }

func (s *stubSTS) ProcessAudio(pcm sts.PcmData, _ sts.Participant) error {
	s.heard = append(s.heard, pcm)
	return nil
}

func (s *stubSTS) SendText(text string, _ sts.Participant) error {
	s.typed = append(s.typed, text)
	return nil
}

func (s *stubSTS) SendFrame(llm.ImagePart) error { return sts.ErrNoImages }
func (s *stubSTS) SetInstructions(string) error  { return nil }
func (s *stubSTS) SetTools([]llm.Tool) error     { return nil }
func (s *stubSTS) Prompt(text string) error      { s.typed = append(s.typed, text); return nil }
func (s *stubSTS) Answer(callID, output string, _ error) error {
	s.answers = append(s.answers, callID+"="+output)
	return nil
}
func (s *stubSTS) Interrupt(playedMs int) error {
	s.interrupts = append(s.interrupts, playedMs)
	return nil
}
func (s *stubSTS) Events() <-chan sts.Event { return s.emitter.Events() }

func (s *stubSTS) Close() error {
	s.closed = true
	s.emitter.Close()
	return nil
}

func (s *stubSTS) Provider() string               { return "stub" }
func (s *stubSTS) Model() string                  { return "stub-model" }
func (s *stubSTS) SampleRate() int                { return 24_000 }
func (s *stubSTS) Capabilities() sts.Capabilities { return s.capabilities }

// toolFreeSTS is a stubSTS that can be asked for a reply that calls no tool.
type toolFreeSTS struct{ *stubSTS }

func (s toolFreeSTS) AnswersWithoutTools() bool { return true }
func (s toolFreeSTS) AnswerWithoutTools(callID, output string, _ error) error {
	s.answers = append(s.answers, callID+"="+output+" (no tools)")
	return nil
}

type STSRouterSuite struct {
	suite.Suite
	ctx context.Context
}

func TestSTSRouterSuite(t *testing.T) {
	suite.Run(t, new(STSRouterSuite))
}

func (s *STSRouterSuite) SetupTest() {
	s.ctx = context.Background()
}

// newRouter routes over the built-in speech-to-speech config, which is what a deployment
// gets when it sets no config file.
func (s *STSRouterSuite) newRouter() *Router {
	s.configure()
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)

	router, err := New(Options{Config: config[routing.STS], Registry: DefaultRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

// newStubbedRouter routes over the built-in config with every real model replaced by a
// stub, so where a request lands can be asked of the deployment's own config without a key
// for any of the vendors in it. Every spec built is recorded, which is how what a provider
// was asked for is checked.
func (s *STSRouterSuite) newStubbedRouter(built *[]routing.Spec) *Router {
	return s.newStubbedRouterKeyed(built, nil)
}

// newStubbedRouterKeyed is newStubbedRouter hashing safety identifiers under safetyKey.
func (s *STSRouterSuite) newStubbedRouterKeyed(built *[]routing.Spec, safetyKey []byte) *Router {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)

	registry := NewRegistry()
	// One provider name can serve models from more than one package, so the stub takes the
	// capabilities of the model it is built for rather than of the provider.
	for _, provider := range config[routing.STS].Providers {
		name := provider.Provider
		if registry.Has(name) {
			continue
		}
		registry.Register(name, func(spec routing.Spec) (sts.STS, error) {
			*built = append(*built, spec)
			stub := newStubSTS()
			stub.capabilities, _ = capabilitiesFor(name, spec.Model)
			return stub, nil
		}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	}

	router, err := New(Options{Config: config[routing.STS], Registry: registry, SafetyKey: safetyKey})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

func (s *STSRouterSuite) TestAConversationIsBuiltWithTheUsersSafetyIdentifierUnderTheRoutersKey() {
	ctx := routing.WithAttribution(s.ctx, routing.Attribution{UserID: "u1"})
	identifiers := map[string]string{}
	for _, key := range []string{"one deployment", "another deployment"} {
		var built []routing.Spec
		session, err := s.newStubbedRouterKeyed(&built, []byte(key)).Start(ctx, Request{CustomerID: "acme", Target: "openai/gpt-realtime-2.1"})
		s.Require().NoError(err)
		s.T().Cleanup(func() { _ = session.Close() })
		s.Require().Len(built, 1)
		identifiers[key] = built[0].SafetyIdentifier
	}

	s.NotEmpty(identifiers["one deployment"])
	s.NotEqual(identifiers["one deployment"], identifiers["another deployment"], "the identifier is hashed under the key the router was given")
}

// newSession returns a session over a stub provider, so event handling is the only thing
// under test.
func (s *STSRouterSuite) newSession() (*Session, *stubSTS) {
	provider := newStubSTS()
	recorder := routing.NewRecorder(routing.STS, nil, nil, nil, slog.Default())
	config := routing.ProviderConfig{Provider: "stub", Model: "stub-model"}
	session := newSession(context.Background(), provider, config, routing.Owner{CustomerID: "acme"}, recorder, recorder.For(routing.LLM), nil)

	s.T().Cleanup(func() {
		_ = session.Close()
		recorder.Close()
	})
	return session, provider
}

// drain reads the session's forwarded events until the channel closes.
func (s *STSRouterSuite) drain(session *Session) []sts.Event {
	var events []sts.Event
	for {
		select {
		case event, open := <-session.Events():
			if !open {
				return events
			}
			events = append(events, event)
		case <-time.After(5 * time.Second):
			s.FailNow("timed out draining the session")
			return events
		}
	}
}

func chunk(generation, index int) sts.AudioChunk {
	return sts.AudioChunk{
		ResponseID: "r",
		Generation: generation,
		Index:      index,
		Audio:      audio.PcmData{Samples: make([]int16, 240), SampleRate: 24_000, Channels: 1},
	}
}

func chunks(events []sts.Event) []sts.AudioChunk {
	var found []sts.AudioChunk
	for _, event := range events {
		if typed, ok := event.(sts.AudioChunk); ok {
			found = append(found, typed)
		}
	}
	return found
}

func (s *STSRouterSuite) TestRouterServesTheSpeechToSpeechModality() {
	s.Equal(routing.STS, s.newRouter().Modality())
}

func (s *STSRouterSuite) TestEveryShortcutResolvesToAProvider() {
	router := s.newRouter()

	for alias := range router.Config().Aliases {
		candidates, err := router.Resolve(s.ctx, alias, nil)
		s.Require().NoErrorf(err, "alias %s", alias)
		s.NotEmptyf(candidates, "alias %s", alias)
	}
}

func (s *STSRouterSuite) TestRegistryKnowsEveryConfiguredProvider() {
	router := s.newRouter()
	registry := DefaultRegistry()

	for _, provider := range router.Config().Providers {
		s.Truef(registry.Has(provider.Provider),
			"%s is configured but has no factory, so it can never serve a request", provider.Provider)
	}
}

func (s *STSRouterSuite) TestOpenAIServesLiveAndRealtimeModelsFromOneName() {
	s.T().Setenv("OPENAI_API_KEY", "sk-test")
	registry := DefaultRegistry()

	for _, model := range []string{"gpt-live-1.2", "gpt-live-1"} {
		live, err := registry.Build("openai", routing.Spec{
			Model:      model,
			Overwrites: json.RawMessage(`{"speech_eagerness":"low","include_input_audio":true}`),
		})
		s.Require().NoError(err, model)
		s.Equal(model, live.Model())
		s.False(live.Capabilities().SemanticTurns, "the Live API has no turn detector to tune")
		s.True(live.Capabilities().FullDuplex, "the Live API can listen while producing audio")
		s.False(live.Capabilities().Accepts("image"), "the Live API over WebSocket does not see")
	}

	_, err := registry.Build("openai", routing.Spec{
		Model:      "gpt-live-1.2",
		Overwrites: json.RawMessage(`{"speech_eagerness":"auto"}`),
	})
	s.Require().ErrorContains(err, "speech_eagerness")

	realtime, err := registry.Build("openai", routing.Spec{Model: "gpt-realtime-2"})
	s.Require().NoError(err)
	s.True(realtime.Capabilities().SemanticTurns, "a Realtime model keeps its semantic turn detector")
	s.False(realtime.Capabilities().FullDuplex, "the Realtime API is not verified for full-duplex audio")
	s.True(realtime.Capabilities().Accepts("image"), "a Realtime model keeps its eyes")
}

// TestABackendModelWithNoPriceIsRefusedBeforeTheVendorIsCalled: the caller names the text
// model a Live voice hands its reasoning to, and the price list has no entry for it, so its
// work would be recorded at nothing. The session is refused as the caller's to change.
func (s *STSRouterSuite) TestABackendModelWithNoPriceIsRefusedBeforeTheVendorIsCalled() {
	s.T().Setenv("OPENAI_API_KEY", "sk-test")
	router := s.newRouter()

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "openai/gpt-live-1",
		Options: options.STS{Overwrites: map[string]json.RawMessage{
			"openai": json.RawMessage(`{"backend_model":"gpt-9-unpriced"}`),
		}},
	})
	s.Require().ErrorIs(err, routing.ErrRequest)
	s.ErrorContains(err, `the backend model "gpt-9-unpriced" is not available`)
}

// TestATranscriberWithNoPriceIsRefusedBeforeTheVendorIsCalled: OpenAI bills writing down the
// caller's turns to the transcriber the caller named, as a row of its own.
func (s *STSRouterSuite) TestATranscriberWithNoPriceIsRefusedBeforeTheVendorIsCalled() {
	s.T().Setenv("OPENAI_API_KEY", "sk-test")
	router := s.newRouter()
	transcribed := true

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "openai/gpt-realtime-2.1",
		Options: options.STS{InputTranscript: &transcribed, Overwrites: map[string]json.RawMessage{
			"openai": json.RawMessage(`{"transcription_model":"gpt-9-transcribe"}`),
		}},
	})
	s.Require().ErrorIs(err, routing.ErrRequest)
	s.ErrorContains(err, `the transcription model "gpt-9-transcribe" is not available`)
}

// TestEveryModelASessionBillsBesideItsOwnIsPriced: the default backend, the default
// transcriber and the transcribers OpenAI documents are each priced in the built-in list.
func (s *STSRouterSuite) TestEveryModelASessionBillsBesideItsOwnIsPriced() {
	s.T().Setenv("OPENAI_API_KEY", "sk-test")
	router := s.newRouter()
	registry := DefaultRegistry()
	transcribed := true
	config := func(model string) routing.ProviderConfig {
		for _, provider := range router.Config().Providers {
			if provider.Provider == "openai" && provider.Model == model {
				return provider
			}
		}
		s.FailNow("the built-in config has no openai/" + model)
		return routing.ProviderConfig{}
	}

	for _, model := range []string{"gpt-live-1.2", "gpt-live-1"} {
		live, err := registry.Build("openai", routing.Spec{Model: model})
		s.Require().NoError(err)
		s.NoError(router.delegatedPriced(live, config(model)), "the default backend for %s", model)
	}

	for _, transcriber := range []string{"", "gpt-4o-mini-transcribe", "gpt-4o-transcribe", "whisper-1"} {
		spec := routing.Spec{Model: "gpt-realtime-2.1", STS: options.STS{InputTranscript: &transcribed}}
		if transcriber != "" {
			spec.Overwrites = json.RawMessage(`{"transcription_model":"` + transcriber + `"}`)
		}
		realtime, err := registry.Build("openai", spec)
		s.Require().NoError(err)
		s.NoErrorf(router.delegatedPriced(realtime, config("gpt-realtime-2.1")), "transcriber %q", transcriber)
	}
}

// TestMetasVoiceBillsItsBackendAsMetasTextModel: Meta's voice is the muse provider, and the
// text model it hands tool calls to is priced as the meta provider's, so the default backend
// passes and one the meta price list lacks is refused before Meta is called.
func (s *STSRouterSuite) TestMetasVoiceBillsItsBackendAsMetasTextModel() {
	s.T().Setenv("META_API_KEY", "test-key")
	router := s.newRouter()
	registry := DefaultRegistry()
	var config routing.ProviderConfig
	for _, provider := range router.Config().Providers {
		if provider.Provider == "muse" && provider.Model == "muse-realtime-voice-1.0" {
			config = provider
		}
	}
	s.Require().Equal("muse", config.Provider, "the built-in config has no muse/muse-realtime-voice-1.0")
	tools := []llm.Tool{{Name: "get_weather"}}

	voice, err := registry.Build("muse", routing.Spec{Model: config.Model, Tools: tools})
	s.Require().NoError(err)
	s.NoError(router.delegatedPriced(voice, config), "the default backend is priced as meta's")

	voice, err = registry.Build("muse", routing.Spec{Model: config.Model, Tools: tools,
		Overwrites: json.RawMessage(`{"backend_model":"muse-9-unpriced"}`)})
	s.Require().NoError(err)
	err = router.delegatedPriced(voice, config)
	s.Require().ErrorIs(err, routing.ErrRequest)
	s.ErrorContains(err, `the backend model "muse-9-unpriced" is not available`)
}

func (s *STSRouterSuite) TestFullDuplexShortcutResolvesToOpenAILive() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "sts-duplex"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })
	s.Equal("openai", session.Provider())
	s.Require().Len(built, 1)
	s.Equal("gpt-live-1.2", built[0].Model)
}

func (s *STSRouterSuite) TestAConfigPromisingWhatItsProviderCannotSendIsRefusedAtBoot() {
	config := routing.ModalityConfig{Providers: []routing.ProviderConfig{{
		Provider:   "qwen",
		Model:      "qwen3.5-omni-plus-realtime",
		Languages:  []string{"en"},
		Realtime:   true,
		Terms:      []options.Term{options.Tools},
		DataPolicy: options.DataHandling{TrainsOnData: options.ClaimUnknown, Retention: options.RetentionUnknown},
	}}}

	_, err := New(Options{Config: config, Registry: DefaultRegistry()})
	s.ErrorContains(err, "declares tools, which its provider cannot express",
		"a term declared and never sent is the one thing terms exist to prevent")
}

func (s *STSRouterSuite) TestAConfigCannotPromiseFullDuplexForOpenAIRealtime() {
	config := routing.ModalityConfig{Providers: []routing.ProviderConfig{{
		Provider:   "openai",
		Model:      "gpt-realtime-2",
		Languages:  []string{"en"},
		Realtime:   true,
		Terms:      []options.Term{options.FullDuplex},
		DataPolicy: options.DataHandling{TrainsOnData: options.ClaimUnknown, Retention: options.RetentionUnknown},
	}}}

	_, err := New(Options{Config: config, Registry: DefaultRegistry()})
	s.ErrorContains(err, "declares full_duplex, which its provider cannot express")
}

func (s *STSRouterSuite) TestBuiltProviderCannotClaimFullDuplexAtSessionStart() {
	config := routing.ModalityConfig{Providers: []routing.ProviderConfig{{
		Provider:   "thirdparty",
		Model:      "duplex",
		Languages:  []string{"en"},
		Realtime:   true,
		Terms:      []options.Term{options.FullDuplex},
		DataPolicy: options.DataHandling{TrainsOnData: options.ClaimUnknown, Retention: options.RetentionUnknown},
	}}}
	registry := NewRegistry()
	registry.Register("thirdparty", func(routing.Spec) (sts.STS, error) { return newStubSTS(), nil })
	router, err := New(Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: "thirdparty/duplex"})
	s.ErrorContains(err, "declares full_duplex, which its provider cannot express")
}

func (s *STSRouterSuite) TestFastConversationalLandsOnGemini4Live() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "sts-fast"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Require().Len(built, 1)
	s.Equal("gemini", session.Provider())
	s.Equal("gemini-4-live", built[0].Model, "the conversation nobody picked a model for gets the one the pin names")
}

func (s *STSRouterSuite) TestAVoiceIdInAnOverwriteDoesNotNarrowTheShortcutAsOnBase() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	// Probed on b1e563f98: sts-fast with only this overwrite was served by gemini/gemini-3.8-live
	// with no voice. No STS vendor reads a voice_id, so there is no voice to keep from a default.
	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "sts-fast",
		Options: options.STS{Overwrites: map[string]json.RawMessage{
			"openai": json.RawMessage(`{"voice_id":"ow-voice"}`),
		}},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Equal("gemini/gemini-4-live", session.Provider()+"/"+session.Model())
	s.Require().Len(built, 1)
	s.Empty(built[0].Voice, "the overwrite is not the spec's voice for STS")
}

func (s *STSRouterSuite) TestAVoiceIdInTheServingVendorsOverwriteIsNotHandedToItAsTheVoice() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "sts-fast",
		Options: options.STS{Overwrites: map[string]json.RawMessage{
			"gemini": json.RawMessage(`{"voice_id":"ow-voice"}`),
		}},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Equal("gemini", session.Provider())
	s.Require().Len(built, 1)
	s.Empty(built[0].Voice, "no STS factory reads a voice_id, so the spec carries none, as on base")
}

func (s *STSRouterSuite) TestSemanticTurnsOnAModelWithoutThemAreRefusedNamingTheModel() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "gemini/gemini-3.8-live",
		Options:    options.STS{TurnDetection: options.TurnSemantic},
	})

	s.ErrorContains(err, `the model "gemini/gemini-3.8-live" does not accept "semantic_turns"`)
	s.Empty(built)
}

func (s *STSRouterSuite) TestSemanticTurnsRouteOnlyToAModelThatReadsTheWords() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "sts-fast",
		Options:    options.STS{TurnDetection: options.TurnSemantic},
	})
	s.ErrorContains(err, "semantic_turns",
		"a caller who asked for semantic turns and got a silence timer could not hear the difference")

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "openai/gpt-realtime-2",
		Options:    options.STS{TurnDetection: options.TurnSemantic},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })
	s.Equal("openai", session.Provider())
	s.Equal(options.TurnSemantic, built[0].STS.TurnDetection)
}

func (s *STSRouterSuite) TestFramesRouteOnlyToAModelThatSees() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)
	sees := true

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "xai/grok-voice-think-fast-2.0",
		Options:    options.STS{Images: &sees},
	})
	s.ErrorContains(err, "no model for the request accepts image input")

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "sts-vision",
		Options:    options.STS{Images: &sees},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })
	s.True(session.Capabilities().Accepts(options.ModalityImage))
}

func (s *STSRouterSuite) TestOverwritesReachOnlyTheVendorTheyName() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)
	overwrites := map[string]json.RawMessage{
		"openai": json.RawMessage(`{"eagerness":"high"}`),
		"gemini": json.RawMessage(`{"thinking_level":"low"}`),
	}

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "openai/gpt-realtime-2",
		Options:    options.STS{Overwrites: overwrites},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Require().Len(built, 1)
	s.JSONEq(`{"eagerness":"high"}`, string(built[0].Overwrites),
		"the model should be handed its own block and nobody else's")
}

func (s *STSRouterSuite) TestToolsInstructionsAndVoiceReachTheFactory() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)
	tools := []llm.Tool{{Name: "get_weather", Description: "Weather in a city."}}

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "gemini/gemini-3.1-flash-live-preview",
		Tools:      tools,
		Options:    options.STS{Instructions: "Be brief.", Voice: "Kore"},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Require().Len(built, 1)
	s.Equal(tools, built[0].Tools, "a model that takes tools only at setup has to get them at start")
	s.Equal("Be brief.", built[0].STS.Instructions)
	s.Equal("Kore", built[0].Voice)
}

func (s *STSRouterSuite) TestACustomVoiceIsRefusedUpFront() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	_, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "sts-fast",
		Options:    options.STS{Voice: options.OwnVoicePrefix + "receptionist"},
	})
	s.ErrorContains(err, "this deployment cannot use the custom voice",
		"none of these models takes a cloned voice, so the honest answer is a refusal, not a lookup at every candidate")
	s.Empty(built, "nothing should have been built for a request that could never be served")
}

func (s *STSRouterSuite) TestAudioFromAnInterruptedReplyIsDroppedOnceItSettles() {
	session, provider := s.newSession()

	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r", Generation: 1, At: time.Now()})
	provider.emitter.Send(chunk(1, 0))
	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r", Generation: 1, Interrupted: true})
	// The model learns of the barge-in a round trip late, so this chunk is the tail the
	// caller talked over.
	provider.emitter.Send(chunk(1, 1))
	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2, At: time.Now()})
	provider.emitter.Send(chunk(2, 0))
	s.Require().NoError(session.Close())

	forwarded := chunks(s.drain(session))
	s.Require().Len(forwarded, 2)
	s.Equal(1, forwarded[0].Generation)
	s.Equal(0, forwarded[0].Index)
	s.Equal(2, forwarded[1].Generation, "the next reply's audio must not be dropped with the last one's")
}

func (s *STSRouterSuite) TestInterruptMutesTheReplyBeforeTheProviderHearsOfIt() {
	session, provider := s.newSession()

	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r", Generation: 1, At: time.Now()})
	provider.emitter.Send(chunk(1, 0))
	// Let the start and the chunk through before interrupting, so the interrupt is
	// unambiguously about a reply in flight. Nothing reads the events until the drain, so
	// both are forwarded once both are queued.
	s.Eventually(func() bool { return len(session.Events()) == 2 }, time.Second, 10*time.Millisecond)

	s.Require().NoError(session.Interrupt(350))
	provider.emitter.Send(chunk(1, 1))
	s.Require().NoError(session.Close())

	s.Equal([]int{350}, provider.interrupts, "the provider should be told how much the listener heard")
	forwarded := chunks(s.drain(session))
	s.Require().Len(forwarded, 1, "audio after the caller cut in must not reach them")
	s.Equal(0, forwarded[0].Index)
}

func (s *STSRouterSuite) TestTheCallersAudioIsBilledAgainstTheReplyThatAnsweredIt() {
	session, provider := s.newSession()
	spoken := audio.PcmData{Samples: make([]int16, 1600), SampleRate: 16_000, Channels: 1}

	s.Require().NoError(session.ProcessAudio(spoken, sts.Participant{ID: "alice"}))
	s.Require().NoError(session.ProcessAudio(spoken, sts.Participant{ID: "alice"}))
	s.Require().Len(provider.heard, 2)

	session.mu.Lock()
	heard := session.heardMs
	session.mu.Unlock()
	s.InDelta(200, heard, 0.001)

	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r", Generation: 1, At: time.Now()})
	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r", Generation: 1})
	s.Eventually(func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.heardMs == 0 && len(session.inFlight) == 0
	}, time.Second, 10*time.Millisecond, "the reply should have claimed the audio it answered and left flight")
}

func (s *STSRouterSuite) TestAFailureNamingAReplyIsSettledByItsCompletion() {
	session, provider := s.newSession()

	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r", Generation: 1, At: time.Now()})
	provider.emitter.Send(sts.Error{ResponseID: "r", Err: context.DeadlineExceeded, Context: "response"})
	s.Eventually(func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		inFlight, ok := session.inFlight["r"]
		return ok && inFlight.errorCode == "response"
	}, time.Second, 10*time.Millisecond, "the failure is remembered, not recorded, so the completion is what settles it")

	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r", Generation: 1})
	s.Eventually(func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return len(session.inFlight) == 0
	}, time.Second, 10*time.Millisecond)
	s.Require().NoError(session.Close())

	var errors, completes int
	for _, event := range s.drain(session) {
		switch event.(type) {
		case sts.Error:
			errors++
		case sts.ResponseComplete:
			completes++
		}
	}
	s.Equal(1, errors, "the failure is still forwarded")
	s.Equal(1, completes)
}

func (s *STSRouterSuite) TestTheSessionForwardsWhatItIsAskedTo() {
	session, provider := s.newSession()

	s.Require().NoError(session.SendText("hello", sts.Participant{ID: "alice"}))
	s.Require().NoError(session.Prompt("greet the caller"))
	s.Require().NoError(session.Answer("call_1", `{"ok":true}`, nil))
	s.ErrorIs(session.SendFrame(llm.ImagePart{}), sts.ErrNoImages)

	s.Equal([]string{"hello", "greet the caller"}, provider.typed)
	s.Equal([]string{`call_1={"ok":true}`}, provider.answers)
	s.Equal(24_000, session.SampleRate())
	s.True(session.Capabilities().Tools)
}

func (s *STSRouterSuite) TestTheSessionAsksForAReplyWithoutToolsOnlyOfAModelThatTakesIt() {
	plain, provider := s.newSession()
	recorder := routing.NewRecorder(routing.STS, nil, nil, nil, slog.Default())
	s.T().Cleanup(recorder.Close)
	toolFree := toolFreeSTS{newStubSTS()}
	session := newSession(context.Background(), toolFree, routing.ProviderConfig{Provider: "stub", Model: "stub-model"},
		routing.Owner{CustomerID: "acme"}, recorder, recorder.For(routing.LLM), nil)
	s.T().Cleanup(func() { _ = session.Close() })

	s.False(plain.AnswersWithoutTools())
	s.ErrorIs(plain.AnswerWithoutTools("call_1", "done", nil), sts.ErrNoToolChoice)
	s.Empty(provider.answers)
	s.True(session.AnswersWithoutTools())
	s.Require().NoError(session.AnswerWithoutTools("call_1", "done", nil))
	s.Equal([]string{"call_1=done (no tools)"}, toolFree.answers)
}

func (s *STSRouterSuite) TestDuplicateCompletionsLeaveTheNextTurnsAudioUnbilled() {
	session, _ := s.newSession()
	complete := sts.ResponseComplete{ResponseID: "r1", Generation: 1}
	s.True(session.observe(complete))
	session.heardMs = 100
	s.False(session.observe(complete))
	s.Equal(100.0, session.heardMs)
	s.False(session.observe(sts.ResponseStarted{ResponseID: "r1", Generation: 1}))
	s.Empty(session.inFlight)
	s.True(session.observe(sts.ResponseComplete{ResponseID: "r2", Generation: 2}))
	s.Zero(session.heardMs)
}

func (s *STSRouterSuite) TestABackendModelOverwriteReachesOpenAIsLiveModelPastTheRealtimeOne() {
	// OpenAI's realtime and Live models read different structs out of the one "openai"
	// block, so the realtime model refusing backend_model is no reason to refuse the
	// request. The commit before this PR served gpt-live-1 here, having built
	// gpt-realtime-2 first (reviewer probe, reviewer-1.md).
	s.T().Setenv("OPENAI_API_KEY", "test-key")
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	vendor := DefaultRegistry()
	var built []string
	registry := NewRegistry()
	for _, provider := range config[routing.STS].Providers {
		name := provider.Provider
		if registry.Has(name) {
			continue
		}
		registry.Register(name, func(spec routing.Spec) (sts.STS, error) {
			built = append(built, name+"/"+spec.Model)
			// OpenAI's own factory decides what it can read; nothing is dialled.
			if name == "openai" {
				if _, err := vendor.Build(name, spec); err != nil {
					return nil, err
				}
			}
			stub := newStubSTS()
			stub.capabilities, _ = capabilitiesFor(name, spec.Model)
			return stub, nil
		}, routing.OverrideBaseURL, routing.OverrideAPIKey)
	}
	router, err := New(Options{Config: config[routing.STS], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{
		CustomerID: "acme",
		Target:     "en-high-accuracy",
		Options: options.STS{
			Providers:  []string{"openai"},
			Overwrites: map[string]json.RawMessage{"openai": json.RawMessage(`{"backend_model":"gpt-6-astra"}`)},
		},
	})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = session.Close() })

	s.Equal("gpt-live-1.2", session.Model())
	s.Equal([]string{"openai/gpt-realtime-2.1", "openai/gpt-realtime-2", "openai/gpt-live-1.2"}, built)
}

func (s *STSRouterSuite) TestSessionDropsStaleOutputTranscriptsAndSynthesizesClosingOutput() {
	session, provider := s.newSession()

	// Generation 1 gets interrupted; late output transcripts from generation 1 must drop.
	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()})
	provider.emitter.Send(sts.OutputTranscript{ResponseID: "r1", Generation: 1, Mode: stt.ModeDelta, Text: "Cut "})
	s.Eventually(func() bool { return len(session.Events()) == 2 }, time.Second, 10*time.Millisecond)
	s.Require().NoError(session.Interrupt(0))
	provider.emitter.Send(sts.OutputTranscript{ResponseID: "r1", Generation: 1, Mode: stt.ModeDelta, Text: "off tail"})
	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r1", Generation: 1, Interrupted: true})

	// Generation 2 streams deltas only (like Gemini / GPT-Live); session must synthesize closing ModeFinal and ResponseComplete.Text.
	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r2", Generation: 2, At: time.Now()})
	provider.emitter.Send(sts.OutputTranscript{ResponseID: "r2", Generation: 2, Mode: stt.ModeDelta, Text: "Fresh "})
	provider.emitter.Send(sts.OutputTranscript{ResponseID: "r2", Generation: 2, Mode: stt.ModeDelta, Text: "answer."})
	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r2", Generation: 2})
	s.Require().NoError(session.Close())

	var r1Out []sts.OutputTranscript
	var r2Out []sts.OutputTranscript
	var r2Complete sts.ResponseComplete
	for _, ev := range s.drain(session) {
		switch typed := ev.(type) {
		case sts.OutputTranscript:
			if typed.ResponseID == "r1" {
				r1Out = append(r1Out, typed)
			} else if typed.ResponseID == "r2" {
				r2Out = append(r2Out, typed)
			}
		case sts.ResponseComplete:
			if typed.ResponseID == "r2" {
				r2Complete = typed
			}
		}
	}
	for _, out := range r1Out {
		s.NotEqual("off tail", out.Text, "stale output transcript after Interrupt must be dropped")
	}
	s.Require().Len(r2Out, 3)
	s.Equal(stt.ModeFinal, r2Out[2].Mode)
	s.Equal("Fresh answer.", r2Out[2].Snapshot)
	s.True(r2Out[2].GroupClosed)
	s.Equal("Fresh answer.", r2Complete.Text)
}

func (s *STSRouterSuite) TestSessionBilledLeaseDoesNotDoubleReserveAudioMs() {
	sessionBilled := leaseFor(sts.Capabilities{SessionBilled: true})
	s.EqualValues(60, sessionBilled[pricing.SessionSeconds])
	s.Zero(sessionBilled[pricing.AudioMs], "session-billed models must not reserve AudioMs alongside SessionSeconds")
}

func (s *STSRouterSuite) TestSTSVendorRatesCoverQwenAudioAndOpenAITranscribers() {
	cfg, err := routing.DefaultConfig()
	s.Require().NoError(err)
	listed, err := routing.Prices(cfg, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	vendor, err := pricing.NewList("vendor", pricing.AllAtCost(listed.Entries()), slog.New(slog.DiscardHandler))
	s.Require().NoError(err)

	for _, model := range []string{"qwen-audio-3.1-realtime-plus", "qwen-audio-3.1-realtime-flash"} {
		qwenQuote := vendor.Quote(pricing.Item{Modality: string(routing.STS), Provider: "qwen", Model: model, Region: pricing.RegionUS}, pricing.Quantities{pricing.AudioMs: 60_000})
		s.Truef(qwenQuote.Rated, "%s must rate AudioMs so turns do not bill $0", model)
		s.Positive(qwenQuote.CostMicros, model)
	}

	miniAudio := vendor.Quote(pricing.Item{Modality: string(routing.STS), Provider: "openai", Model: "gpt-4o-mini-transcribe", Region: pricing.RegionUS}, pricing.Quantities{pricing.InputAudioTokens: 1_000_000})
	s.EqualValues(3_000_000, miniAudio.CostMicros, "gpt-4o-mini-transcribe audio tokens must bill at $3/M, not the $1.25/M text rate")
}

func (s *STSRouterSuite) TestSessionSuppressesTranscriptsWhenExplicitlyDisabled() {
	provider := newStubSTS()
	config := routing.ProviderConfig{Provider: "stub", Model: "stub-sts"}
	recorder := routing.NewRecorder(routing.STS, nil, nil, nil, nil)
	session := newSessionWithSuppression(s.ctx, provider, config, routing.Owner{CustomerID: "acme"}, recorder, recorder.For(routing.LLM), nil, true, true)

	provider.emitter.Send(sts.InputTranscript{Participant: sts.Participant{ID: "caller"}, Mode: stt.ModeFinal, Text: "hidden"})
	provider.emitter.Send(sts.ResponseStarted{ResponseID: "r1", Generation: 1, At: time.Now()})
	provider.emitter.Send(sts.OutputTranscript{ResponseID: "r1", Generation: 1, Mode: stt.ModeDelta, Text: "hidden reply"})
	provider.emitter.Send(sts.ResponseComplete{ResponseID: "r1", Generation: 1})
	s.Require().NoError(session.Close())

	for _, ev := range s.drain(session) {
		_, isIn := ev.(sts.InputTranscript)
		_, isOut := ev.(sts.OutputTranscript)
		s.False(isIn, "input transcripts must be suppressed when explicitly disabled")
		s.False(isOut, "output transcripts must be suppressed when explicitly disabled")
	}
}

func (s *STSRouterSuite) TestTransportDropIsNotRecordedAsFatalWhileVendorRefusalIs() {
	s.True(transportDrop(sts.Error{Context: "read", Err: &websocket.CloseError{Code: websocket.CloseAbnormalClosure}, Fatal: true}))
	s.True(transportDrop(sts.Error{Context: "read", Err: &websocket.CloseError{Code: websocket.CloseInternalServerErr}, Fatal: true}))
	s.False(transportDrop(sts.Error{Context: "read", Err: &websocket.CloseError{Code: websocket.ClosePolicyViolation}, Fatal: true}))
	s.False(transportDrop(sts.Error{Context: "read", Err: &websocket.CloseError{Code: 4503}, Fatal: true}))
	s.False(transportDrop(sts.Error{Context: "resume", Err: &websocket.CloseError{Code: websocket.CloseAbnormalClosure}, Fatal: true}))
}

func (s *STSRouterSuite) TestGeminiLive1AndDuplexBuildWithExpectedCapabilities() {
	s.T().Setenv("GOOGLE_API_KEY", "test-key")
	registry := DefaultRegistry()

	live, err := registry.Build("gemini", routing.Spec{Model: "gemini-live-1", Voice: "Kore"})
	s.Require().NoError(err)
	s.Equal("gemini", live.Provider())
	s.Equal("gemini-live-1", live.Model())
	s.False(live.Capabilities().FullDuplex)
	s.False(live.Capabilities().SessionBilled)
	s.True(live.Capabilities().Text)
	s.True(live.Capabilities().Tools)

	duplex, err := registry.Build("gemini", routing.Spec{
		Model:      "gemini-live-duplex-1",
		Voice:      "Kore",
		Overwrites: json.RawMessage(`{"thinking_level":"low"}`),
	})
	s.Require().NoError(err)
	s.Equal("gemini", duplex.Provider())
	s.Equal("gemini-live-duplex-1", duplex.Model())
	s.True(duplex.Capabilities().FullDuplex)
	s.True(duplex.Capabilities().SessionBilled)
	s.False(duplex.Capabilities().Text)
	s.True(duplex.Capabilities().Tools)
	s.True(duplex.Capabilities().ToolsMidSession)

	liveDefaultVoice, err := registry.Build("gemini", routing.Spec{Model: "gemini-4-live"})
	s.Require().NoError(err)
	liveVoiced, ok := liveDefaultVoice.(sts.Voiced)
	s.Require().True(ok)
	s.Equal("Sulafat", liveVoiced.Voice())

	duplexDefaultVoice, err := registry.Build("gemini", routing.Spec{Model: "gemini-live-duplex-1"})
	s.Require().NoError(err)
	voiced, ok := duplexDefaultVoice.(sts.Voiced)
	s.Require().True(ok)
	s.Equal("Fola", voiced.Voice())

	_, err = registry.Build("gemini", routing.Spec{
		Model:      "gemini-live-duplex-1",
		Overwrites: json.RawMessage(`{"start_sensitivity":"HIGH"}`),
	})
	s.Require().Error(err, "BidiGenerateContent-only overwrites must be rejected on gemini-live-duplex-1")
}

func (s *STSRouterSuite) TestGeminiLive1AndDuplexTargetsRouteWithExpectedShortcuts() {
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	live, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "gemini/gemini-live-1"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = live.Close() })
	s.Equal("gemini/gemini-live-1", live.Provider()+"/"+live.Model())

	duplex, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "gemini/gemini-live-duplex-1"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = duplex.Close() })
	s.Equal("gemini/gemini-live-duplex-1", duplex.Provider()+"/"+duplex.Model())
	s.True(duplex.Capabilities().FullDuplex)
	s.True(duplex.Capabilities().SessionBilled)
	s.False(duplex.Capabilities().Text)

	fast, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "sts-fast"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = fast.Close() })
	s.Equal("gemini/gemini-4-live", fast.Provider()+"/"+fast.Model())

	defaultDuplex, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "sts-duplex"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = defaultDuplex.Close() })
	s.Equal("openai/gpt-live-1.2", defaultDuplex.Provider()+"/"+defaultDuplex.Model())
}

func (s *STSRouterSuite) TestEUSTSRoutesOpenAIToTheEURegionalEndpoints() {
	s.T().Setenv("OPENAI_EU_API_KEY", "eu-sts-key")
	var built []routing.Spec
	router := s.newStubbedRouter(&built)

	rt, err := router.Start(s.ctx, Request{CustomerID: "acme", Region: "eu", Target: "openai/gpt-realtime-2.1"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = rt.Close() })
	s.Equal("wss://eu.api.openai.com/v1/realtime", built[len(built)-1].BaseURL)
	s.Equal("eu-sts-key", built[len(built)-1].APIKey)

	live, err := router.Start(s.ctx, Request{CustomerID: "acme", Region: "eu", Target: "openai/gpt-live-1.2"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = live.Close() })
	s.Equal("wss://eu.api.openai.com/v1/live/sessions", built[len(built)-1].BaseURL)
	s.Equal("eu-sts-key", built[len(built)-1].APIKey)
}
