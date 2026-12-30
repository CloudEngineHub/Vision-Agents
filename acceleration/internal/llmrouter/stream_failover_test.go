package llmrouter

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/redis/rueidis"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openaicompat"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing/failovertest"
)

// openAIStreamEvents returns an SSE body formatted for the OpenAI Responses API.
func openAIStreamEvents(events ...string) string {
	var body strings.Builder
	for _, event := range events {
		body.WriteString("data: ")
		body.WriteString(event)
		body.WriteString("\n\n")
	}
	return body.String()
}

// uniqueVendor returns a provider name unique to one test so router_failovers_total checks stay
// isolated from other tests running in the same process.
func uniqueVendor(prefix string) string {
	return prefix + strings.ToLower(rand.Text())
}

// startOpenAIFallbackRouter starts a router whose alias prefers an OpenAI Responses server and
// falls back to an Anthropic Messages server, using unique provider names so failover metrics
// are isolated per test.
func startOpenAIFallbackRouter(t *testing.T, primaryHandler, backupHandler http.HandlerFunc, gate routing.Gate) (*Session, string, string) {
	t.Helper()
	primary := httptest.NewServer(primaryHandler)
	t.Cleanup(primary.Close)
	backup := httptest.NewServer(backupHandler)
	t.Cleanup(backup.Close)

	primaryVendor := uniqueVendor("openai")
	backupVendor := uniqueVendor("anthropic")

	registry := NewRegistry()
	registry.Register(primaryVendor, func(spec routing.Spec) (Provider, error) {
		return Started(openai.New(openai.Options{APIKey: "test", BaseURL: primary.URL, Model: spec.Model}))
	})
	registry.Register(backupVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: backup.URL, Model: spec.Model}))
	})

	router, err := New(Options{
		Registry: registry,
		Gate:     gate,
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: primaryVendor, Model: "gpt-5.6-luna", Languages: []string{"en"}},
				{Provider: backupVendor, Model: "claude-opus-5", Languages: []string{"en"}},
			},
			Aliases: map[string]routing.Alias{
				"assistant": {
					Prefer: primaryVendor + "/gpt-5.6-luna",
					Only:   []string{primaryVendor + "/gpt-5.6-luna", backupVendor + "/claude-opus-5"},
				},
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(router.Close)

	session, err := router.Start(t.Context(), Request{CustomerID: "customer", Target: "assistant"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	require.Equal(t, primaryVendor, session.Provider())
	return session, primaryVendor, backupVendor
}

func TestOpenAICreditExhaustedInStreamBeforeFirstTokenFailsOverToFallback(t *testing.T) {
	var backupAsked atomic.Int32
	session, primaryVendor, backupVendor := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_001","status":"in_progress"}}`,
				`{"type":"response.failed","response":{"id":"resp_001","status":"failed","error":{"code":"credit_balance_exhausted","message":"Your credit balance is exhausted."}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			backupAsked.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Opus answer", 12, 3))
		},
		nil,
	)

	var timingsMu sync.Mutex
	var timings []llm.CallTiming
	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
		OnTiming: func(timing llm.CallTiming) {
			timingsMu.Lock()
			timings = append(timings, timing)
			timingsMu.Unlock()
		},
	})
	require.NoError(t, err)

	var createdCount, failedCount int
	for stream.Next() {
		switch stream.Current().(type) {
		case llm.ResponseCreated:
			createdCount++
		case llm.ResponseFailed:
			failedCount++
		}
	}
	require.NoError(t, stream.Err())

	response := stream.Response()
	require.Equal(t, llm.StatusCompleted, response.Status)
	require.Equal(t, "Opus answer", response.OutputText)
	require.Equal(t, "anthropic", response.Provider)
	require.Equal(t, "claude-opus-5", response.Model)
	require.EqualValues(t, 12, response.Usage.InputTokens)
	require.EqualValues(t, 3, response.Usage.OutputTokens)
	require.Equal(t, 1, createdCount, "only one ResponseCreated is emitted to the caller")
	require.Zero(t, failedCount, "the failed primary event is not forwarded downstream")
	require.EqualValues(t, 1, backupAsked.Load())
	require.Empty(t, session.children, "the fallback child session is released when the stream finishes")

	require.Equal(t, map[string]float64{"llm session vendor": 1}, failovertest.Of(t, primaryVendor))
	require.Empty(t, failovertest.Of(t, backupVendor))

	timingsMu.Lock()
	defer timingsMu.Unlock()
	require.Len(t, timings, 2)
	require.Equal(t, primaryVendor, timings[0].Provider)
	require.False(t, timings[0].Success)
	require.Equal(t, "provider_error", timings[0].ErrorCode)
	require.Zero(t, timings[0].TTFTMs)
	require.Equal(t, backupVendor, timings[1].Provider)
	require.True(t, timings[1].Success)
}

func TestOpenAIErrorEventCreditExhaustedInStreamFailsOverToFallback(t *testing.T) {
	session, primaryVendor, backupVendor := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"error","code":"credit_balance_exhausted","message":"Your credit balance is exhausted.","param":null,"sequence_number":0}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Backup answer", 8, 2))
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.NoError(t, err)
	require.Equal(t, "Backup answer", response.OutputText)
	require.Equal(t, "anthropic", response.Provider)
	require.Equal(t, map[string]float64{"llm session vendor": 1}, failovertest.Of(t, primaryVendor))
	require.Empty(t, failovertest.Of(t, backupVendor))
}

func TestOpenAIStreamErrorAfterFirstTextDeltaDoesNotFailOver(t *testing.T) {
	var backupAsked atomic.Int32
	session, primaryVendor, _ := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_002","status":"in_progress"}}`,
				`{"type":"response.output_text.delta","delta":"Partial "}`,
				`{"type":"response.failed","response":{"id":"resp_002","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits mid-stream"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			backupAsked.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Should never be asked", 5, 2))
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.ErrorContains(t, err, "credit_balance_exhausted")
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Equal(t, "Partial ", response.OutputText)
	require.Zero(t, backupAsked.Load(), "a stream that already emitted text must never fail over")
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestOpenAIStreamErrorAfterReasoningDeltaDoesNotFailOver(t *testing.T) {
	var backupAsked atomic.Int32
	session, primaryVendor, _ := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_003","status":"in_progress"}}`,
				`{"type":"response.reasoning_text.delta","delta":"Thinking..."}`,
				`{"type":"response.failed","response":{"id":"resp_003","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			backupAsked.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Should never be asked", 5, 2))
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Equal(t, "Thinking...", response.ReasoningText)
	require.Zero(t, backupAsked.Load(), "a stream that already emitted reasoning must never fail over")
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestOpenAIStreamErrorAfterToolCallStartedDoesNotFailOver(t *testing.T) {
	var backupAsked atomic.Int32
	session, primaryVendor, _ := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_004","status":"in_progress"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"search_docs"}}`,
				`{"type":"response.failed","response":{"id":"resp_004","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			backupAsked.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Should never be asked", 5, 2))
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Zero(t, backupAsked.Load(), "a stream that already started a tool call must never fail over")
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestOpenAINonFailoverablePromptErrorInStreamDoesNotFailOver(t *testing.T) {
	var backupAsked atomic.Int32
	session, primaryVendor, _ := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_005","status":"in_progress"}}`,
				`{"type":"response.failed","response":{"id":"resp_005","status":"failed","error":{"code":"invalid_prompt","message":"The prompt violates policy"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			backupAsked.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Should never be asked", 5, 2))
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.ErrorContains(t, err, "invalid_prompt")
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Zero(t, backupAsked.Load())
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestOpenAICompatClient400InStreamDoesNotFailOver(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"error\":{\"code\":400,\"type\":\"invalid_request_error\",\"message\":\"bad request\"}}\n\n")
	}))
	defer primary.Close()
	var backupAsked atomic.Int32
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		backupAsked.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, claudeAnswer("Should never be asked", 5, 2))
	}))
	defer backup.Close()

	primaryVendor := uniqueVendor("compat")
	backupVendor := uniqueVendor("anthropic")
	registry := NewRegistry()
	registry.Register(primaryVendor, func(spec routing.Spec) (Provider, error) {
		return Started(openaicompat.New(openaicompat.Options{
			Provider: primaryVendor, Model: spec.Model, StatsModel: spec.Model,
			APIKey: "test", BaseURL: primary.URL,
		}))
	})
	registry.Register(backupVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: backup.URL, Model: spec.Model}))
	})
	router, err := New(Options{
		Registry: registry,
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: primaryVendor, Model: "m", Languages: []string{"en"}},
				{Provider: backupVendor, Model: "claude-opus-5", Languages: []string{"en"}},
			},
			Aliases: map[string]routing.Alias{
				"assistant": {Prefer: primaryVendor + "/m", Only: []string{primaryVendor + "/m", backupVendor + "/claude-opus-5"}},
			},
		},
	})
	require.NoError(t, err)
	defer router.Close()

	session, err := router.Start(t.Context(), Request{CustomerID: "customer", Target: "assistant"})
	require.NoError(t, err)
	defer session.Close()

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Zero(t, backupAsked.Load(), "a client 400 error in stream must not fail over")
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestStreamFailoverExhaustsAllCandidatesAndReturnsCleanError(t *testing.T) {
	session, primaryVendor, backupVendor := startOpenAIFallbackRouter(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_006","status":"in_progress"}}`,
				`{"type":"response.failed","response":{"id":"resp_006","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"Backup overloaded"}}`)
		},
		nil,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.ErrorContains(t, err, "credit_balance_exhausted")
	require.ErrorContains(t, err, backupVendor+"/claude-opus-5")
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Empty(t, session.children)
	require.Empty(t, failovertest.Of(t, primaryVendor), "nothing took the response over")
	require.Empty(t, failovertest.Of(t, backupVendor))
}

func TestMultiHopStreamFailoverMovesPastTwoFailedStreamsToThirdCandidate(t *testing.T) {
	var firstAsked, secondAsked, thirdAsked atomic.Int32
	firstServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstAsked.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, openAIStreamEvents(
			`{"type":"response.created","response":{"id":"resp_a","status":"in_progress"}}`,
			`{"type":"response.failed","response":{"id":"resp_a","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
		))
	}))
	defer firstServer.Close()
	secondServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondAsked.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"billing_error\",\"message\":\"Billing issue\"}}\n\n")
	}))
	defer secondServer.Close()
	thirdServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		thirdAsked.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, claudeAnswer("Third answered", 9, 4))
	}))
	defer thirdServer.Close()

	firstVendor := uniqueVendor("first")
	secondVendor := uniqueVendor("second")
	thirdVendor := uniqueVendor("third")

	registry := NewRegistry()
	registry.Register(firstVendor, func(spec routing.Spec) (Provider, error) {
		return Started(openai.New(openai.Options{APIKey: "test", BaseURL: firstServer.URL, Model: spec.Model}))
	})
	registry.Register(secondVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: secondServer.URL, Model: spec.Model}))
	})
	registry.Register(thirdVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: thirdServer.URL, Model: spec.Model}))
	})

	router, err := New(Options{
		Registry: registry,
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: firstVendor, Model: "gpt-5.6-luna", Languages: []string{"en"}},
				{Provider: secondVendor, Model: "claude-sonnet-5", Languages: []string{"en"}},
				{Provider: thirdVendor, Model: "claude-opus-5", Languages: []string{"en"}},
			},
		},
	})
	require.NoError(t, err)
	defer router.Close()

	session, err := router.Start(t.Context(), Request{
		CustomerID: "customer",
		Providers:  []string{firstVendor + "/gpt-5.6-luna", secondVendor + "/claude-sonnet-5", thirdVendor + "/claude-opus-5"},
	})
	require.NoError(t, err)
	defer session.Close()

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.NoError(t, err)
	require.Equal(t, "Third answered", response.OutputText)
	require.Equal(t, "claude-opus-5", response.Model)
	require.EqualValues(t, 1, firstAsked.Load())
	require.EqualValues(t, 1, secondAsked.Load())
	require.EqualValues(t, 1, thirdAsked.Load())
	require.Empty(t, session.children)
	require.Equal(t, map[string]float64{"llm session vendor": 1}, failovertest.Of(t, firstVendor))
	require.Equal(t, map[string]float64{"llm session vendor": 1}, failovertest.Of(t, secondVendor))
	require.Empty(t, failovertest.Of(t, thirdVendor))
}

func TestStreamFailoverWorksWhenHedgingIsEnabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := uniqueVendor("alpha")
		backup := uniqueVendor("beta")
		r := newRig(t, lateAfter, original, backup)
		asked := r.ask(t.Context(), r.params())

		r.script(original).Fail(&llm.ProviderFailure{
			Err:  fmt.Errorf("openai: credit_balance_exhausted: out of credits"),
			Code: "credit_balance_exhausted",
		}, "stream")
		synctest.Wait()

		require.True(t, asked.answered())
		require.NoError(t, asked.err)

		done := make(chan llm.Response, 1)
		go func() {
			done <- drain(asked.stream)
		}()
		synctest.Wait()

		require.Equal(t, 1, r.requests(backup), "failover opened backup immediately without waiting for hedge timer")
		r.say(backup, "Fallback answer")
		r.script(backup).Done()
		synctest.Wait()

		response := <-done
		require.Equal(t, llm.StatusCompleted, response.Status)
		require.Equal(t, backup, response.Provider)
		require.Equal(t, "Fallback answer", response.OutputText)
		require.Equal(t, map[string]float64{"llm session vendor": 1}, failovertest.Of(t, original))
		require.Empty(t, failovertest.Of(t, backup))
	})
}

func TestStreamFailoverDoesNotRunForConversationBoundRequests(t *testing.T) {
	primaryVendor := uniqueVendor("primary")
	backupVendor := uniqueVendor("backup")
	primary := newStubLLM()
	primary.capabilities.Store = true
	backup := newStubLLM()
	backup.capabilities.Store = true

	registry := NewRegistry()
	registry.Register(primaryVendor, func(routing.Spec) (Provider, error) { return Started[llm.LLM](primary, nil) })
	registry.Register(backupVendor, func(routing.Spec) (Provider, error) { return Started[llm.LLM](backup, nil) })
	router, err := New(Options{
		Registry: registry,
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: primaryVendor, Model: "m", Languages: []string{"en"}},
				{Provider: backupVendor, Model: "m", Languages: []string{"en"}},
			},
			Aliases: map[string]routing.Alias{
				"assistant": {Prefer: primaryVendor + "/m", Only: []string{primaryVendor + "/m", backupVendor + "/m"}},
			},
		},
	})
	require.NoError(t, err)
	defer router.Close()

	session, err := router.Start(t.Context(), Request{CustomerID: "customer", Target: "assistant"})
	require.NoError(t, err)
	defer session.Close()

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:                 "turn-1",
		PreviousResponseID: "resp_prev",
		Input:              []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)
	primary.script(0).Fail(&llm.ProviderFailure{
		Err:  fmt.Errorf("openai: credit_balance_exhausted: out of credits"),
		Code: "credit_balance_exhausted",
	}, "stream")

	response, err := llm.Collect(stream)
	require.Error(t, err)
	require.Equal(t, llm.StatusFailed, response.Status)
	require.Empty(t, backup.asked, "a response bound to provider-held history must never fail over")
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestStreamFailoverNeverReachesAModelThePolicyDoesNotAllow(t *testing.T) {
	primaryVendor := uniqueVendor("openai")
	backupVendor := uniqueVendor("anthropic")
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, openAIStreamEvents(
			`{"type":"response.created","response":{"id":"resp_008","status":"in_progress"}}`,
			`{"type":"response.failed","response":{"id":"resp_008","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
		))
	}))
	defer primary.Close()
	var backupAsked atomic.Int32
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		backupAsked.Add(1)
	}))
	defer backup.Close()

	registry := NewRegistry()
	registry.Register(primaryVendor, func(spec routing.Spec) (Provider, error) {
		return Started(openai.New(openai.Options{APIKey: "test", BaseURL: primary.URL, Model: spec.Model}))
	})
	registry.Register(backupVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: backup.URL, Model: spec.Model}))
	})
	router, err := New(Options{
		Registry: registry,
		Gate:     allowing{primaryVendor + "/gpt-5.6-luna"},
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: primaryVendor, Model: "gpt-5.6-luna", Languages: []string{"en"}},
				{Provider: backupVendor, Model: "claude-opus-5", Languages: []string{"en"}},
			},
			Aliases: map[string]routing.Alias{
				"assistant": {Prefer: primaryVendor + "/gpt-5.6-luna", Only: []string{primaryVendor + "/gpt-5.6-luna", backupVendor + "/claude-opus-5"}},
			},
		},
	})
	require.NoError(t, err)
	defer router.Close()

	session, err := router.Start(t.Context(), Request{CustomerID: "customer", Target: "assistant"})
	require.NoError(t, err)
	defer session.Close()

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	_, err = llm.Collect(stream)
	require.ErrorContains(t, err, routing.ErrModelNotAllowed.Error())
	require.Zero(t, backupAsked.Load())
	require.Empty(t, failovertest.Of(t, primaryVendor))
}

func TestStreamFailoverSkipsHedgeCandidateThatAlreadyFailed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		alpha := uniqueVendor("alpha")
		beta := uniqueVendor("beta")
		gamma := uniqueVendor("gamma")
		r := newRig(t, lateAfter, alpha, beta, gamma)
		asked := r.ask(t.Context(), r.params())

		// Alpha stays silent past lateAfter so the hedge asks beta.
		pass(lateAfter)
		require.Equal(t, 1, r.requests(alpha))
		require.Equal(t, 1, r.requests(beta))
		require.Zero(t, r.requests(gamma))

		// Beta fails before output, leaving alpha running alone.
		r.script(beta).Fail(&llm.ProviderFailure{
			Err:  fmt.Errorf("beta: credit_balance_exhausted: out of credits"),
			Code: "credit_balance_exhausted",
		}, "stream")
		synctest.Wait()
		require.False(t, asked.answered())

		// Alpha then fails before output too; stream failover must skip beta and go to gamma.
		r.script(alpha).Fail(&llm.ProviderFailure{
			Err:  fmt.Errorf("alpha: credit_balance_exhausted: out of credits"),
			Code: "credit_balance_exhausted",
		}, "stream")
		synctest.Wait()

		require.True(t, asked.answered())
		require.NoError(t, asked.err)

		done := make(chan llm.Response, 1)
		go func() {
			done <- drain(asked.stream)
		}()
		synctest.Wait()

		require.Equal(t, 1, r.requests(alpha))
		require.Equal(t, 1, r.requests(beta), "already-failed hedge candidate must not be asked again")
		require.Equal(t, 1, r.requests(gamma), "stream failover moves straight to the next untried candidate")

		r.say(gamma, "Gamma answer")
		r.script(gamma).Done()
		synctest.Wait()

		response := <-done
		require.Equal(t, llm.StatusCompleted, response.Status)
		require.Equal(t, gamma, response.Provider)
		require.Equal(t, "Gamma answer", response.OutputText)
	})
}

// fakeQuotaRedis is an in-process RESP2 server implementing the subset of commands quota.Limiter
// executes (EVALSHA for reserve.lua and adjust.lua, HGETALL, HINCRBY, EXPIRE) so daily-quota
// reservation accounting can be tested without an external Redis instance.
type fakeQuotaRedis struct {
	listener net.Listener
	mu       sync.Mutex
	buckets  map[string][2]int64 // key -> [messages, tokens]
	wg       sync.WaitGroup
}

func newFakeQuotaRedis(t *testing.T) (*fakeQuotaRedis, rueidis.Client) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	fake := &fakeQuotaRedis{
		listener: listener,
		buckets:  map[string][2]int64{},
	}
	fake.wg.Add(1)
	go func() {
		defer fake.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			fake.wg.Add(1)
			go func() {
				defer fake.wg.Done()
				fake.serve(conn)
			}()
		}
	}()

	client, err := rueidis.NewClient(rueidis.ClientOption{
		InitAddress:       []string{listener.Addr().String()},
		DisableCache:      true,
		AlwaysRESP2:       true,
		DisableRetry:      true,
		ForceSingleClient: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		client.Close()
		_ = listener.Close()
		fake.wg.Wait()
	})
	return fake, client
}

func (f *fakeQuotaRedis) totals() (messages, tokens int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, counts := range f.buckets {
		messages += counts[0]
		tokens += counts[1]
	}
	return messages, tokens
}

func (f *fakeQuotaRedis) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	for {
		cmd, err := readRESPArray(reader)
		if err != nil {
			return
		}
		if len(cmd) == 0 {
			continue
		}
		name := strings.ToUpper(cmd[0])
		switch name {
		case "PING":
			_, _ = writer.WriteString("+PONG\r\n")
		case "HELLO":
			_, _ = writer.WriteString("*2\r\n$5\r\nproto\r\n:2\r\n")
		case "CLIENT", "QUIT":
			_, _ = writer.WriteString("+OK\r\n")
		case "EVALSHA", "EVAL":
			// EVALSHA <sha> <numkeys> <key> <args...>
			key := cmd[3]
			args := cmd[4:]
			f.mu.Lock()
			switch len(args) {
			case 4:
				// reserve.lua: msg_limit, tok_limit, tok_hold, ttl
				msgLimit, _ := strconv.ParseInt(args[0], 10, 64)
				tokLimit, _ := strconv.ParseInt(args[1], 10, 64)
				tokHold, _ := strconv.ParseInt(args[2], 10, 64)
				counts := f.buckets[key]
				if (msgLimit > 0 && counts[0] >= msgLimit) || (tokLimit > 0 && counts[1] >= tokLimit) {
					fmt.Fprintf(writer, "*3\r\n:0\r\n:%d\r\n:%d\r\n", counts[0], counts[1])
				} else {
					counts[0]++
					counts[1] += tokHold
					f.buckets[key] = counts
					fmt.Fprintf(writer, "*3\r\n:1\r\n:%d\r\n:%d\r\n", counts[0], counts[1])
				}
			case 3:
				// adjust.lua: delta_messages, delta_tokens, ttl
				dmsg, _ := strconv.ParseInt(args[0], 10, 64)
				dtok, _ := strconv.ParseInt(args[1], 10, 64)
				counts, exists := f.buckets[key]
				if dmsg <= 0 && dtok <= 0 && !exists {
					_, _ = writer.WriteString("*2\r\n:0\r\n:0\r\n")
				} else {
					counts[0] = max(counts[0]+dmsg, 0)
					counts[1] = max(counts[1]+dtok, 0)
					f.buckets[key] = counts
					fmt.Fprintf(writer, "*2\r\n:%d\r\n:%d\r\n", counts[0], counts[1])
				}
			default:
				_, _ = writer.WriteString("-ERR unsupported script\r\n")
			}
			f.mu.Unlock()
		case "HGETALL":
			f.mu.Lock()
			counts, exists := f.buckets[cmd[1]]
			f.mu.Unlock()
			if !exists {
				_, _ = writer.WriteString("*0\r\n")
			} else {
				msgs := strconv.FormatInt(counts[0], 10)
				toks := strconv.FormatInt(counts[1], 10)
				fmt.Fprintf(writer, "*4\r\n$8\r\nmessages\r\n$%d\r\n%s\r\n$6\r\ntokens\r\n$%d\r\n%s\r\n",
					len(msgs), msgs, len(toks), toks)
			}
		case "HINCRBY":
			inc, _ := strconv.ParseInt(cmd[3], 10, 64)
			f.mu.Lock()
			counts := f.buckets[cmd[1]]
			var val int64
			if cmd[2] == "messages" {
				counts[0] += inc
				val = counts[0]
			} else {
				counts[1] += inc
				val = counts[1]
			}
			f.buckets[cmd[1]] = counts
			f.mu.Unlock()
			fmt.Fprintf(writer, ":%d\r\n", val)
		case "EXPIRE":
			_, _ = writer.WriteString(":1\r\n")
		default:
			fmt.Fprintf(writer, "-ERR unsupported command %s\r\n", name)
		}
		if err := writer.Flush(); err != nil {
			return
		}
	}
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0, n)
	for range n {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimSuffix(strings.TrimSuffix(hdr, "\n"), "\r")
		length, err := strconv.Atoi(hdr[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, length+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		parts = append(parts, string(buf[:length]))
	}
	return parts, nil
}

func startOpenAIFallbackRouterWithQuota(t *testing.T, primaryHandler, backupHandler http.HandlerFunc, limiter *quota.Limiter, caller routing.Caller) *Session {
	t.Helper()
	primary := httptest.NewServer(primaryHandler)
	t.Cleanup(primary.Close)
	backup := httptest.NewServer(backupHandler)
	t.Cleanup(backup.Close)

	primaryVendor := uniqueVendor("openai")
	backupVendor := uniqueVendor("anthropic")

	registry := NewRegistry()
	registry.Register(primaryVendor, func(spec routing.Spec) (Provider, error) {
		return Started(openai.New(openai.Options{APIKey: "test", BaseURL: primary.URL, Model: spec.Model}))
	})
	registry.Register(backupVendor, func(spec routing.Spec) (Provider, error) {
		return Started(anthropic.New(anthropic.Options{APIKey: "test", BaseURL: backup.URL, Model: spec.Model}))
	})

	router, err := New(Options{
		Registry: registry,
		Quota:    limiter,
		Config: routing.ModalityConfig{
			Providers: []routing.ProviderConfig{
				{Provider: primaryVendor, Model: "gpt-5.6-luna", Languages: []string{"en"}},
				{Provider: backupVendor, Model: "claude-opus-5", Languages: []string{"en"}},
			},
			Aliases: map[string]routing.Alias{
				"assistant": {
					Prefer: primaryVendor + "/gpt-5.6-luna",
					Only:   []string{primaryVendor + "/gpt-5.6-luna", backupVendor + "/claude-opus-5"},
				},
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(router.Close)

	session, err := router.Start(t.Context(), Request{CustomerID: "customer", Caller: caller, Target: "assistant"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestStreamFailoverCommitsSingleMessageAndBackupTokensToDailyQuota(t *testing.T) {
	fakeRedis, client := newFakeQuotaRedis(t)
	limiter, err := quota.New(client, quota.Limits{MessagesPerDay: 2, TokensPerDay: 1_000}, nil, slog.Default())
	require.NoError(t, err)
	caller := routing.Caller{UserID: "user-commit", Verified: true}

	session := startOpenAIFallbackRouterWithQuota(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_q1","status":"in_progress"}}`,
				`{"type":"response.failed","response":{"id":"resp_q1","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, claudeAnswer("Backup answer", 12, 3))
		},
		limiter,
		caller,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	response, err := llm.Collect(stream)
	require.NoError(t, err)
	require.Equal(t, "Backup answer", response.OutputText)

	status, err := limiter.Allow(t.Context(), "customer", caller)
	require.NoError(t, err)
	require.EqualValues(t, 1, status.Remaining, "failover commits exactly 1 message, not 2")

	limiter.Close()
	messages, tokens := fakeRedis.totals()
	require.EqualValues(t, 1, messages, "exactly 1 message committed to daily quota")
	require.EqualValues(t, 15, tokens, "backup's 12 input + 3 output tokens committed to daily quota")
}

func TestStreamFailoverReleasesDailyQuotaReservationWhenAllBackupsFail(t *testing.T) {
	fakeRedis, client := newFakeQuotaRedis(t)
	limiter, err := quota.New(client, quota.Limits{MessagesPerDay: 1, TokensPerDay: 1_000}, nil, slog.Default())
	require.NoError(t, err)
	caller := routing.Caller{UserID: "user-release", Verified: true}

	session := startOpenAIFallbackRouterWithQuota(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, openAIStreamEvents(
				`{"type":"response.created","response":{"id":"resp_q2","status":"in_progress"}}`,
				`{"type":"response.failed","response":{"id":"resp_q2","status":"failed","error":{"code":"credit_balance_exhausted","message":"Out of credits"}}}`,
			))
		},
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"Backup overloaded"}}`)
		},
		limiter,
		caller,
	)

	stream, err := session.Create(t.Context(), llm.ResponseParams{
		ID:    "turn-1",
		Input: []llm.Message{{Role: llm.User, Content: "Hello"}},
	})
	require.NoError(t, err)

	_, err = llm.Collect(stream)
	require.Error(t, err)

	status, err := limiter.Allow(t.Context(), "customer", caller)
	require.NoError(t, err, "reservation was released cleanly so the caller is not blocked")
	require.EqualValues(t, 1, status.Remaining)

	limiter.Close()
	messages, tokens := fakeRedis.totals()
	require.Zero(t, messages, "no message leaked when all backups failed")
	require.Zero(t, tokens, "no tokens leaked when all backups failed")
}
