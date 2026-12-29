package llmrouter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/deepseek"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/llmtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/options"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing/pricingtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// stubLLM stands in for a real provider so a session can be driven without credentials.
type stubLLM struct {
	asked  []llm.ResponseParams
	closed bool
	// scripts are the responses handed out, newest last, so a test can drive one after
	// the session has returned it.
	scripts []*llmtest.Script
	// capabilities is what this stub claims to accept.
	capabilities llm.Capabilities
	// createDelay is how long Create takes, as a provider takes to answer with its headers.
	createDelay time.Duration
	// createErr, if set, is what Create fails with, as a vendor that is down answers.
	createErr error
}

func newStubLLM() *stubLLM { return &stubLLM{} }

func (s *stubLLM) Start(context.Context) error { return nil }

func (s *stubLLM) Create(_ context.Context, params llm.ResponseParams) (*llm.Stream, error) {
	if s.createDelay > 0 {
		time.Sleep(s.createDelay)
	}
	s.asked = append(s.asked, params)
	if s.createErr != nil {
		return nil, s.createErr
	}

	script := llmtest.New(llm.StreamOptions{
		ResponseID: params.ID,
		Provider:   s.Provider(),
		Model:      s.Model(),
	})
	s.scripts = append(s.scripts, script)
	return script.Stream(), nil
}

// script is the response handed out for the nth request, so a test can write it.
func (s *stubLLM) script(n int) *llmtest.Script { return s.scripts[n] }

func (s *stubLLM) Close() error {
	s.closed = true
	for _, script := range s.scripts {
		script.Done()
	}
	return nil
}

func (s *stubLLM) Provider() string               { return "stub" }
func (s *stubLLM) Model() string                  { return "stub-model" }
func (s *stubLLM) Capabilities() llm.Capabilities { return s.capabilities }

type LLMRouterSuite struct {
	suite.Suite
	ctx context.Context
}

func TestLLMRouterSuite(t *testing.T) {
	suite.Run(t, new(LLMRouterSuite))
}

func (s *LLMRouterSuite) SetupTest() {
	s.ctx = context.Background()
}

// newRouter routes over the built-in LLM config, which is what a deployment gets when it
// sets no config file. Every catalog provider's env var is set so resolution tests measure
// the catalog's own ranking regardless of which keys the test shell happens to hold.
func (s *LLMRouterSuite) newRouter() *Router {
	s.configure()
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)

	router, err := New(Options{Config: config[routing.LLM], Registry: DefaultRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	return router
}

// newSession returns a session over a stub provider, so event handling is the only thing
// under test.
func (s *LLMRouterSuite) newSession() (*Session, *stubLLM) {
	return s.sessionFor(routing.ProviderConfig{
		Provider: "stub",
		Model:    "stub-model",
		Price: routing.Price{
			PerMillionInputTokens:  1,
			PerMillionOutputTokens: 2,
		},
	})
}

func (s *LLMRouterSuite) sessionFor(config routing.ProviderConfig) (*Session, *stubLLM) {
	provider := newStubLLM()
	prices, err := routing.Prices(routing.Config{routing.LLM: {Providers: []routing.ProviderConfig{config}}}, slog.Default())
	s.Require().NoError(err)
	recorder := routing.NewRecorder(routing.LLM, nil, nil, prices, slog.Default())
	session := newSession(provider, config, routing.Owner{CustomerID: "acme"}, recorder, nil)

	s.T().Cleanup(func() {
		_ = session.Close()
		recorder.Close()
	})
	return session, provider
}

func (s *LLMRouterSuite) TestRouterServesTheLLMModality() {
	s.Equal(routing.LLM, s.newRouter().Modality())
}

func (s *LLMRouterSuite) TestEveryShortcutResolvesToAProvider() {
	router := s.newRouter()

	for alias := range router.Config().Aliases {
		candidates, err := router.Resolve(s.ctx, alias, nil)
		s.Require().NoErrorf(err, "alias %s", alias)
		s.NotEmptyf(candidates, "alias %s", alias)
	}
}

func (s *LLMRouterSuite) TestLLMFastResolvesToALowLatencyModel() {
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-fast", nil)
	s.Require().NoError(err)
	s.Require().NotEmpty(candidates)

	for _, candidate := range candidates {
		s.Equal(routing.LowLatency, candidate.Config.Tier,
			"llm-fast must never pick a model chosen for quality over speed")
	}
}

func (s *LLMRouterSuite) TestLowLatencyAndQualityShortcutsPickDifferentModels() {
	router := s.newRouter()

	fast, err := router.Resolve(s.ctx, "en-low-latency", nil)
	s.Require().NoError(err)
	best, err := router.Resolve(s.ctx, "en-high-accuracy", nil)
	s.Require().NoError(err)

	s.Require().NotEmpty(fast)
	s.Require().NotEmpty(best)
	s.NotEqual(fast[0].Config.Name(), best[0].Config.Name(),
		"asking for speed and asking for quality should not land on the same model")
}

func (s *LLMRouterSuite) TestLLMFastGoesToTheModelItPins() {
	// llm-fast names the model this deployment wants rather than leaving it to whichever
	// of the tier is measuring quickest, so consecutive turns are answered by the same
	// model.
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-fast", nil)
	s.Require().NoError(err)

	s.Equal("gemini/gemini-3.5-flash-lite", candidates[0].Config.Name())
	s.True(slices.ContainsFunc(candidates, func(candidate routing.Candidate) bool {
		return candidate.Config.Name() == "gemini/gemini-3.8-flash"
	}), "3.8 Flash stays behind it as failover")
}

func (s *LLMRouterSuite) TestTheSimulationCallerGetsTheModelThatLLMFastPrefers() {
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-scenario-runner", nil)
	s.Require().NoError(err)

	s.Equal("gemini/gemini-3.5-flash-lite", candidates[0].Config.Name())
}

func (s *LLMRouterSuite) TestLLMThinkingGoesToTheModelItPins() {
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-thinking", nil)
	s.Require().NoError(err)

	s.Equal("anthropic/claude-opus-5-6", candidates[0].Config.Name())
	s.Greater(len(candidates), 1, "the rest of the tier has to stay behind it as failover")
}

func (s *LLMRouterSuite) TestTheQualityShortcutsPinAModelInEveryRegion() {
	// Claude has no EU entry, so without a second pin the EU would get whichever of the
	// tier is healthiest.
	s.T().Setenv("OPENAI_EU_API_KEY", "eu-key")
	router := s.newRouter()

	for target, want := range map[string]struct{ us, eu string }{
		"llm-smart":    {"anthropic/claude-opus-5-6", "openai/gpt-6.3-astra"},
		"llm-thinking": {"anthropic/claude-opus-5-6", "openai/gpt-6.2-sol"},
	} {
		candidates, err := router.Resolve(s.ctx, target, nil)
		s.Require().NoError(err)

		first := map[string]string{}
		for _, candidate := range candidates {
			if _, met := first[candidate.Config.Region]; !met {
				first[candidate.Config.Region] = candidate.Config.Name()
			}
		}
		s.Equal(want.us, first[pricing.RegionUS], target)
		s.Equal(want.eu, first[pricing.RegionEU], target)
		s.Equal(want.eu, candidates[1].Config.Name(), "%s fails over to its second pin first", target)
	}
}

func (s *LLMRouterSuite) TestLLMThinkingResolvesToAQualityModel() {
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-thinking", nil)
	s.Require().NoError(err)
	s.Require().NotEmpty(candidates)

	for _, candidate := range candidates {
		s.Equal(routing.HighQuality, candidate.Config.Tier,
			"what the conversation carries on without should never be picked for speed")
	}
}

func (s *LLMRouterSuite) TestLLMModeratorPrefersLunaThenGemmaThenSol() {
	// The agent moderator reviews on GPT-5.6 Luna for now. Our own Gemma deployment stands
	// behind it, and GPT-6.2 Sol catches both being down or Gemma being unconfigured.
	router := s.newRouter()

	candidates, err := router.Resolve(s.ctx, "llm-moderator", nil)
	s.Require().NoError(err)

	var usNames, euNames []string
	for _, candidate := range candidates {
		switch candidate.Config.Region {
		case pricing.RegionUS:
			usNames = append(usNames, candidate.Config.Name())
		case pricing.RegionEU:
			euNames = append(euNames, candidate.Config.Name())
		}
	}
	s.Equal([]string{"openai/gpt-5.6-luna", "gemma/gemma-4-26B-A4B-it", "openai/gpt-6.2-sol"}, usNames)
	s.Equal([]string{"openai/gpt-5.6-luna", "openai/gpt-6.2-sol"}, euNames)
}

func (s *LLMRouterSuite) TestAnUnknownTargetIsRejected() {
	_, err := s.newRouter().Resolve(s.ctx, "no-such-model", nil)

	s.Error(err)
}

func (s *LLMRouterSuite) TestSessionForwardsRequestsToTheProvider() {
	session, provider := s.newSession()

	_, err := session.Create(s.ctx, llm.ResponseParams{
		ID:    "c1",
		Input: []llm.Message{{Role: llm.User, Content: "hi"}},
	})
	s.Require().NoError(err)

	s.Require().Len(provider.asked, 1)
	s.Equal("c1", provider.asked[0].ID)
}

func (s *LLMRouterSuite) TestClosingAResponseAbandonsOnlyThatOne() {
	// A caller running several responses at once has to be able to abandon only the one
	// whose premise has gone stale.
	session, provider := s.newSession()

	first, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: prompt()})
	s.Require().NoError(err)
	second, err := session.Create(s.ctx, llm.ResponseParams{ID: "c2", Input: prompt()})
	s.Require().NoError(err)

	s.Require().NoError(first.Close())
	provider.script(1).OutputText("still going")
	provider.script(1).Done()

	s.Equal(llm.StatusCancelled, drain(first).Status)
	s.Equal("still going", drain(second).OutputText,
		"abandoning one response leaves the other alone")
}

// prompt is the smallest input a request can carry.
func prompt() []llm.Message {
	return []llm.Message{{Role: llm.User, Content: "hi"}}
}

// drain reads a stream to the end and returns what it settled as.
func drain(stream *llm.Stream) llm.Response {
	for stream.Next() {
	}
	return stream.Response()
}

func (s *LLMRouterSuite) TestSessionForwardsEveryProviderEvent() {
	session, provider := s.newSession()

	stream, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: prompt()})
	s.Require().NoError(err)

	provider.script(0).OutputText("Hi")
	provider.script(0).Done()

	var events []llm.Event
	for stream.Next() {
		events = append(events, stream.Current())
	}

	s.Require().Len(events, 3, "the session observes events without swallowing them")
	s.IsType(llm.ResponseCreated{}, events[0])
	s.IsType(llm.OutputTextDelta{}, events[1])
	s.IsType(llm.ResponseCompleted{}, events[2])
}

func (s *LLMRouterSuite) TestEachProviderResponseReportsItsOwnTiming() {
	session, provider := s.newSession()
	provider.createDelay = 25 * time.Millisecond
	var timings []llm.CallTiming
	stream, err := session.Create(s.ctx, llm.ResponseParams{
		ID: "flow-1", Purpose: "flow", TurnID: "turn-1", Input: prompt(),
		OnTiming: func(timing llm.CallTiming) { timings = append(timings, timing) },
	})
	s.Require().NoError(err)
	provider.script(0).OutputText("continue")
	provider.script(0).Done()
	_ = drain(stream)

	s.Require().Len(timings, 1)
	s.Equal("flow-1", timings[0].OperationID)
	s.Equal("turn-1", timings[0].TurnID)
	s.Equal("flow", timings[0].Purpose)
	s.Equal("stub-model", timings[0].Model)
	s.True(timings[0].Success)
	s.Positive(timings[0].DurationMs)
	s.GreaterOrEqual(timings[0].TTFTMs, 25.0,
		"time waiting for response headers must be included in the model call")
	s.GreaterOrEqual(timings[0].DurationMs, timings[0].TTFTMs)
}

func (s *LLMRouterSuite) TestHeaderWaitIsNotAFirstTokenForAnEmptyReply() {
	session, provider := s.newSession()
	provider.createDelay = 25 * time.Millisecond
	var timing llm.CallTiming
	stream, err := session.Create(s.ctx, llm.ResponseParams{
		ID: "empty", Input: prompt(),
		OnTiming: func(value llm.CallTiming) { timing = value },
	})
	s.Require().NoError(err)
	s.Require().NoError(stream.Close())
	_ = drain(stream)
	s.Zero(timing.TTFTMs, "no token arrived, so the header wait is not a first-token time")
	s.GreaterOrEqual(timing.DurationMs, 25.0)
}

func (s *LLMRouterSuite) TestSessionIdentityComesFromTheRoutingConfig() {
	// A provider registered under a different name still aggregates under the config's
	// name, so stats and health stay coherent.
	session, _ := s.sessionFor(routing.ProviderConfig{
		Provider: "deepseek",
		Model:    "DeepSeek-V4-Flash-0731",
	})

	s.Equal("deepseek", session.Provider())
	s.Equal("DeepSeek-V4-Flash-0731", session.Model())
}

func (s *LLMRouterSuite) TestSessionExposesThePriceItWillBeBilledAt() {
	session, _ := s.newSession()

	s.EqualValues(3_000_000, session.Quote(routing.Usage{
		InputTokens:  1_000_000,
		OutputTokens: 1_000_000,
	}).CostMicros, "a million tokens each way at $1 in and $2 out is $3")
}

func (s *LLMRouterSuite) TestAResponseIsQuotedWithItsCacheWritesAndTier() {
	session, _ := s.sessionFor(routing.ProviderConfig{Provider: "openai", Model: "gpt", Price: routing.Price{
		PerMillionInputTokens:           2,
		PerMillionCacheWriteInputTokens: 2.5,
		PerMillionOutputTokens:          12,
		ServiceTiers:                    map[string]float64{"flex": 0.5},
	}})

	quote := session.QuoteResponse(llm.Response{ServiceTier: "flex", Usage: llm.Usage{
		InputTokens:        2_389,
		InputTokensDetails: llm.InputTokensDetails{CacheWriteTokens: 2_386},
		OutputTokens:       22,
	}})

	s.EqualValues(3_118, quote.CostMicros, "3 fresh, 2,386 written and 22 generated tokens, at half price")
}

func (s *LLMRouterSuite) TestSessionReportsWhatTheModelAccepts() {
	session, provider := s.newSession()
	s.Empty(session.Capabilities().ReasoningEfforts)

	provider.capabilities = llm.Capabilities{ReasoningEfforts: []string{"low"}}
	s.Equal([]string{"low"}, session.Capabilities().ReasoningEfforts)
}

func (s *LLMRouterSuite) TestClosingTheSessionClosesTheProvider() {
	session, provider := s.newSession()

	s.Require().NoError(session.Close())

	s.True(provider.closed)
}

func (s *LLMRouterSuite) TestClosingTwiceIsSafe() {
	session, _ := s.newSession()

	s.NoError(session.Close())
	s.NoError(session.Close())
}

func (s *LLMRouterSuite) TestErrorCodeExplainsTheFailure() {
	s.Equal("provider_error", errorCode(llm.Response{Status: llm.StatusFailed}))
	s.Empty(errorCode(llm.Response{Status: llm.StatusCompleted}))
	s.Equal(routing.ErrorCancelled, errorCode(llm.Response{Status: llm.StatusCancelled}),
		"a response the caller abandoned is recorded as that, not as a provider failure")
	s.Equal(routing.ErrorRefused, errorCode(llm.Response{Status: llm.StatusFailed, Refused: true}),
		"a response the screen refused is no provider failure")
	s.Equal(routing.ErrorRefused, errorCode(llm.Response{Status: llm.StatusFailed, Refused: true, TimedOut: true}),
		"the refusal is what ended it, whatever deadline it also ran past")
}

func (s *LLMRouterSuite) TestARefusalWithoutUsageIsEstimatedAsAFailureAfterOutputIs() {
	s.True(unreported(llm.Response{Status: llm.StatusFailed, Refused: true}),
		"the screen cut it off before the vendor said what it used, as a cancel does")
	s.True(unreported(llm.Response{Status: llm.StatusFailed, Refused: true, OutputText: "Sure"}))
	s.False(unreported(llm.Response{Status: llm.StatusFailed, Refused: true, UsageReported: true}),
		"a vendor that said what it used is taken at its word")
	s.True(unreported(llm.Response{Status: llm.StatusFailed, OutputText: "Sure"}),
		"what streamed before the failure was generated, and the vendor bills it")
	s.False(unreported(llm.Response{Status: llm.StatusFailed}),
		"a failure before any output took nothing")
}

func (s *LLMRouterSuite) TestAnAbandonedResponseIsStillBilled() {
	// What it generated before being cut off was generated all the same.
	session, provider := s.newSession()

	stream, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: prompt()})
	s.Require().NoError(err)
	provider.script(0).OutputText("half a sen")
	provider.script(0).Usage(llm.Usage{InputTokens: 10, OutputTokens: 4})

	s.Require().True(stream.Next())
	s.Require().True(stream.Next())
	s.Require().NoError(stream.Close())

	response := drain(stream)
	s.Equal(llm.StatusCancelled, response.Status)
	s.EqualValues(4, response.Usage.OutputTokens)
}

func (s *LLMRouterSuite) TestAFailedResponseStillSettles() {
	// One turn is one row: the failure is carried on the response rather than written as
	// a row of its own.
	session, provider := s.newSession()

	stream, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: prompt()})
	s.Require().NoError(err)
	provider.script(0).Fail(errors.New("the model is down"), "stream")

	s.Equal(llm.StatusFailed, drain(stream).Status)
	s.ErrorContains(stream.Err(), "the model is down")
}

func (s *LLMRouterSuite) TestStartFailsWhenNoCandidateCanBeBuilt() {
	// Nothing is registered, so every candidate for the shortcut fails and the caller is
	// told rather than handed a session that cannot answer.
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)

	router, err := New(Options{Config: config[routing.LLM], Registry: NewRegistry()})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: "llm-fast"})

	s.Error(err)
	s.ErrorContains(err, "llm-fast")
}

func (s *LLMRouterSuite) TestStartFailsOverToTheNextCandidate() {
	// The first candidate cannot be built, so routing moves on rather than giving up.
	// This is what keeps a shortcut working while Gemma is undeployed.
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)

	registry := NewRegistry()
	registry.Register("deepseek", func(routing.Spec) (Provider, error) {
		return nil, errors.New("no credentials")
	})
	registry.Register("openai", func(routing.Spec) (Provider, error) {
		provider := newStubLLM()
		provider.capabilities.InputModalities = []string{llm.ModalityImage}
		return Started[llm.LLM](provider, nil)
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)

	router, err := New(Options{Config: config[routing.LLM], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "llm-fast"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })

	s.Equal("openai", session.Provider(), "the candidate that could be built served the turn")
}

func (s *LLMRouterSuite) TestTheBuiltInOpusEntrySeesWhatItDeclares() {
	sent := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		s.NoError(json.NewDecoder(r.Body).Decode(&body))
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, claudeAnswer("a rose", 5, 2))
	}))
	s.T().Cleanup(server.Close)
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	registry := NewRegistry()
	registry.Register(anthropic.ProviderName, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: server.URL, Model: spec.Model}))
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)
	router, err := New(Options{Config: config[routing.LLM], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "anthropic/claude-opus-5-5", InputModalities: []string{llm.ModalityImage}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })
	stream, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: []llm.Message{{
		Role:  llm.User,
		Parts: []llm.ContentPart{{Text: "what flower"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}},
	}}})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)

	s.Equal("a rose", response.OutputText)
	body := <-sent
	s.Equal("claude-opus-5-5", body["model"])
	s.Contains(fmt.Sprint(body["messages"]), "base64")
}

func (s *LLMRouterSuite) TestTheBuiltInDeepSeekV41FlashEntrySeesWhatItDeclares() {
	sent := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		s.NoError(json.NewDecoder(r.Body).Decode(&body))
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"red"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	s.T().Cleanup(server.Close)
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	registry := NewRegistry()
	registry.Register(deepseek.ProviderName, func(spec routing.Spec) (Provider, error) {
		return Started(deepseek.New(deepseek.Options{APIKey: "test", BaseURL: server.URL, Model: spec.Model}))
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)
	router, err := New(Options{Config: config[routing.LLM], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "deepseek/DeepSeek-V4.1-Flash-1214", InputModalities: []string{llm.ModalityImage}})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })
	stream, err := session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: []llm.Message{{
		Role:  llm.User,
		Parts: []llm.ContentPart{{Text: "what colour"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}},
	}}})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)

	s.Equal("red", response.OutputText)
	body := <-sent
	s.Equal("deepseek-ai/DeepSeek-V4.1-Flash-1214", body["model"])
	content := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	s.Equal("image_url", content[1].(map[string]any)["type"])
}

func (s *LLMRouterSuite) TestDeepSeekV41FlashTakesNoImageThroughAShortcut() {
	asked := make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	s.T().Cleanup(server.Close)
	defaults, err := routing.DefaultConfig()
	s.Require().NoError(err)
	flash, ok := defaults[routing.LLM].Provider("deepseek/DeepSeek-V4.1-Flash-1214")
	s.Require().True(ok)
	registry := NewRegistry()
	registry.Register(deepseek.ProviderName, func(spec routing.Spec) (Provider, error) {
		return Started(deepseek.New(deepseek.Options{APIKey: "test", BaseURL: server.URL, Model: spec.Model}))
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)
	router, err := New(Options{Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{flash},
		Aliases:   map[string]routing.Alias{"fast": {}, "vlm": {RequireInputModalities: []string{llm.ModalityImage}}},
	}, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)

	_, err = router.Start(s.ctx, Request{CustomerID: "acme", Target: "vlm", InputModalities: []string{llm.ModalityImage}})
	s.ErrorContains(err, `the target "vlm" has no model`, "an image shortcut does not reach it")

	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "fast"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })
	s.False(session.Capabilities().Accepts(llm.ModalityImage), "reached through a shortcut, it is text-only")
	_, err = session.Create(s.ctx, llm.ResponseParams{ID: "c1", Input: []llm.Message{{
		Role:  llm.User,
		Parts: []llm.ContentPart{{Text: "what colour"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}},
	}}})
	s.ErrorContains(err, "does not accept image input")

	// Nor as the failover of a model that sees.
	down := newStubLLM()
	down.capabilities.InputModalities = []string{llm.ModalityImage}
	down.createErr = errors.New("down")
	registry.Register("down", func(routing.Spec) (Provider, error) { return Started[llm.LLM](down, nil) })
	failing, err := New(Options{Config: routing.ModalityConfig{
		Providers: []routing.ProviderConfig{{Provider: "down", Model: "model", Languages: []string{"en"}, InputModalities: []string{llm.ModalityImage}}, flash},
		Aliases:   map[string]routing.Alias{"vlm": {RequireInputModalities: []string{llm.ModalityImage}}, "fast": {Prefer: "down/model"}},
	}, Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(failing.Close)
	session, err = failing.Start(s.ctx, Request{CustomerID: "acme", Target: "fast"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })
	s.Equal("down", session.Provider())
	_, err = session.Create(s.ctx, llm.ResponseParams{ID: "c2", Input: []llm.Message{{
		Role:  llm.User,
		Parts: []llm.ContentPart{{Text: "what colour"}, {Image: &llm.ImagePart{MIME: "image/jpeg", Data: []byte{0xff, 0xd8, 0xff}}}},
	}}})
	s.ErrorContains(err, "does not accept image input")
	s.Empty(asked, "nothing was sent upstream")
}

func (s *LLMRouterSuite) TestClaudesCacheIsCountedAndPricedLikeAnyOtherCache() {
	// Of a 100k-token prompt, 90k were read from the cache and 9k written to it.
	answer := strings.Replace(claudeAnswer("done", 1000, 10), `"input_tokens":1000`,
		`"input_tokens":1000,"cache_creation_input_tokens":9000,"cache_read_input_tokens":90000`, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, answer)
	}))
	s.T().Cleanup(server.Close)
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	registry := NewRegistry()
	registry.Register(anthropic.ProviderName, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: server.URL, Model: spec.Model}))
	}, routing.OverrideAPIKey, routing.OverrideBaseURL)
	router, err := New(Options{Config: config[routing.LLM], Registry: registry})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "anthropic/claude-opus-5-5"})
	s.Require().NoError(err)
	s.T().Cleanup(func() { session.Close() })

	timings := make(chan llm.CallTiming, 1)
	stream, err := session.Create(s.ctx, llm.ResponseParams{
		Input:    []llm.Message{{Role: llm.User, Content: "why"}},
		OnTiming: func(timing llm.CallTiming) { timings <- timing },
	})
	s.Require().NoError(err)
	_, err = llm.Collect(stream)
	s.Require().NoError(err)

	timing := <-timings
	s.EqualValues(100_000, timing.InputTokens, "the whole prompt, cached and written parts included")
	s.EqualValues(90_000, timing.CachedInputTokens)
	// 1k fresh, 90k read, 9k written and 10 out, at the prices the router bills with: the
	// vendor list's rates times the factor.
	list, err := routing.Prices(config, slog.New(slog.DiscardHandler))
	s.Require().NoError(err)
	opus := pricing.Item{Modality: "llm", Provider: anthropic.ProviderName, Model: "claude-opus-5-5", Region: pricing.RegionUS}
	s.Equal(pricingtest.Micros(s.T(), list, opus, pricing.Quantities{pricing.InputTokens: 1_000,
		pricing.CachedInputTokens: 90_000, pricing.CacheWriteInputTokens: 9_000, pricing.OutputTokens: 10}), timing.CostMicros)
}

func (s *LLMRouterSuite) TestVisionFailoverRejectsContradictoryAdapterCapabilities() {
	config := routing.ModalityConfig{
		Providers: []routing.ProviderConfig{
			{Provider: "text", Model: "model", Languages: []string{"en"}, InputModalities: []string{"image"}},
			{Provider: "vision", Model: "model", Languages: []string{"en"}, InputModalities: []string{"image"}},
		},
		Aliases: map[string]routing.Alias{"vlm": {RequireInputModalities: []string{"image"}}},
	}
	registry := NewRegistry()
	registry.Register("text", func(routing.Spec) (Provider, error) { return Started[llm.LLM](newStubLLM(), nil) })
	registry.Register("vision", func(routing.Spec) (Provider, error) {
		p := newStubLLM()
		p.capabilities.InputModalities = []string{"image"}
		return Started[llm.LLM](p, nil)
	})
	router, err := New(Options{Config: config, Registry: registry})
	s.Require().NoError(err)
	defer router.Close()
	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "vlm"})
	s.Require().NoError(err)
	defer session.Close()
	s.Equal("vision", session.Provider())
}

func (s *LLMRouterSuite) TestDirectModelSendsConfiguredReasoningToProvider() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Thinking struct {
				Type string `json:"type"`
			} `json:"thinking"`
			Effort string `json:"reasoning_effort"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Thinking.Type != "enabled" || request.Effort != "low" {
			http.Error(w, "missing configured reasoning", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"test\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Configured\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	s.T().Setenv("BASETEN_API_KEY", "test-key")
	s.T().Setenv("DEEPSEEK_BASE_URL", server.URL+"/v1")
	router, err := New(Options{
		Registry: DefaultRegistry(),
		Config: routing.ModalityConfig{Providers: []routing.ProviderConfig{{
			Provider: "deepseek", Model: "DeepSeek-V4-Pro-0813", Languages: []string{"en"},
			Thinking: true, ReasoningEffort: "low",
		}}},
	})
	s.Require().NoError(err)
	defer router.Close()
	session, err := router.Start(s.ctx, Request{CustomerID: "acme", Target: "deepseek/DeepSeek-V4-Pro-0813", LanguageHints: []string{"en"}})
	s.Require().NoError(err)
	defer session.Close()
	stream, err := session.Create(s.T().Context(), llm.ResponseParams{Input: []llm.Message{{Role: llm.User, Content: "Hello"}}})
	s.Require().NoError(err)
	response, err := llm.Collect(stream)
	s.Require().NoError(err)
	s.Equal("Configured", response.OutputText)
}

// An agent that asks for zero retention and names no model still needs one for each kind of work
// the router does for it: its answers, its floor decisions, its hard parts and its review.
func (s *LLMRouterSuite) TestDefaultShortcutsHaveAUSModelThatNeitherTrainsNorRetains() {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := New(Options{Registry: DefaultRegistry(), Config: config[routing.LLM]})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	no := false

	for _, target := range []string{"llm-fast", "llm-flow", "llm-thinking", "multilingual-high-accuracy"} {
		met, err := router.Meets(s.ctx, "acme", target, "", options.DataPolicy{AllowTraining: &no, Retention: options.RetentionNone})
		s.Require().NoError(err)
		s.True(met, target)
	}
}

// An agent for health data asks for a BAA too, which only OpenAI has signed.
func (s *LLMRouterSuite) TestDefaultShortcutsHaveAModelForHealthData() {
	config, err := routing.DefaultConfig()
	s.Require().NoError(err)
	router, err := New(Options{Registry: DefaultRegistry(), Config: config[routing.LLM]})
	s.Require().NoError(err)
	s.T().Cleanup(router.Close)
	no, yes := false, true
	policy := options.DataPolicy{AllowTraining: &no, Retention: options.RetentionNone, HIPAA: &yes}

	for _, region := range []string{pricing.RegionUS, pricing.RegionEU} {
		for _, target := range []string{"openai/gpt-5.6-luna", "llm-fast", "llm-flow", "llm-thinking", "multilingual-high-accuracy"} {
			met, err := router.Meets(s.ctx, "acme", target, region, policy)
			s.Require().NoError(err)
			s.True(met, "%s in %s", target, region)
		}
	}
	for _, provider := range config[routing.LLM].Providers {
		s.Equal(provider.Provider == "openai", provider.Permits(policy), provider.Name())
	}
}
