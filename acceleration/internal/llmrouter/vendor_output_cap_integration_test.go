//go:build integration

package llmrouter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/mistral"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy/policytest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
)

// capVendor is an OpenAI or a Chat Completions endpoint that answers every request at once and
// keeps the output cap each one was sent with, nil when it was sent none.
type capVendor struct {
	*httptest.Server
	mu   sync.Mutex
	caps []any
}

func newCapVendor(t *testing.T, capField, answer string) *capVendor {
	v := &capVendor{}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		v.mu.Lock()
		v.caps = append(v.caps, body[capField])
		v.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(v.Close)
	return v
}

func (v *capVendor) sentCaps() []any {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]any(nil), v.caps...)
}

const chatAnswer = `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"

// gptOn is OpenAI's GPT-6 Luna at server.
func gptOn(t *testing.T, server *httptest.Server) Provider {
	provider, err := Started(openai.New(openai.Options{Model: gptModel, APIKey: "test", BaseURL: server.URL}))
	require.NoError(t, err)
	return provider
}

// geminiOn is Gemini 4 Neon at server.
func geminiOn(t *testing.T, server *httptest.Server) Provider {
	provider, err := Started(gemini.New(gemini.Options{Model: geminiModel, APIKey: "test", BaseURL: server.URL}))
	require.NoError(t, err)
	return provider
}

// mistralOn is Mistral Medium at server.
func mistralOn(t *testing.T, server *httptest.Server) Provider {
	provider, err := Started(mistral.New(mistral.Options{Model: mistralModel, APIKey: "test", BaseURL: server.URL}))
	require.NoError(t, err)
	return provider
}

// gpt is GPT-6 Luna at a vendor that keeps the max_output_tokens it is sent.
func gpt(t *testing.T) (Provider, *capVendor) {
	server := newCapVendor(t, "max_output_tokens", responsesAnswer)
	return gptOn(t, server.Server), server
}

// geminiNeon is Gemini 4 Neon at a vendor that keeps the max_completion_tokens it is sent.
func geminiNeon(t *testing.T) (Provider, *capVendor) {
	server := newCapVendor(t, "max_completion_tokens", chatAnswer)
	return geminiOn(t, server.Server), server
}

// cacheWritePrice is $5 a million input tokens, $10 a million cache write tokens and $25 a million
// output tokens.
var cacheWritePrice = routing.Price{PerMillionInputTokens: 5, PerMillionCacheWriteInputTokens: 10, PerMillionOutputTokens: 25}

// created asks session for an uncapped response to the one-token prompt and reads it to its end.
func created(t *testing.T, session *Session) {
	createdFrom(t, session, prompt())
}

// createdFrom asks session for an uncapped response to input and reads it to its end.
func createdFrom(t *testing.T, session *Session, input []llm.Message) {
	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: input})
	require.NoError(t, err)
	drain(stream)
}

// 6,000 micros (millionths of a dollar) of trial credit pay for 4,096 output tokens at $1 a
// million. They do not pay for the 128,000 tokens GPT may write or the 65,536 Gemini may write.
func TestAnUncappedGPTOrGeminiResponseIsReservedForWhatTheModelMayWrite(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	for _, model := range []func(*testing.T) (Provider, *capVendor){gpt, geminiNeon} {
		owner := trialOwner(t, money, 6_000)
		provider, server := model(t)
		session := pricedSession(t, money, owner, provider, routing.Price{PerMillionOutputTokens: 1})

		_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

		require.ErrorIs(t, err, policy.ErrNoCredits)
		require.Empty(t, server.sentCaps(), "the capVendor is never asked")
	}
}

// The same 6,000 micros pay for the 5,000 tokens the caller asked for, so that response is
// admitted and sent as it is.
func TestAGPTOrGeminiResponseWithACapTheCreditCoversIsAdmitted(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	for _, model := range []func(*testing.T) (Provider, *capVendor){gpt, geminiNeon} {
		owner := trialOwner(t, money, 6_000)
		provider, server := model(t)
		session := pricedSession(t, money, owner, provider, routing.Price{PerMillionOutputTokens: 1})

		stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt(), MaxOutputTokens: 5_000})

		require.NoError(t, err)
		drain(stream)
		require.Equal(t, []any{5_000.0}, server.sentCaps())
	}
}

// A per-request cap of 800,005 micros pays for exactly 32,000 output tokens after the 5 micros
// prompt, so that is the cap each vendor is sent and what is held.
func TestAnUncappedGPTOrGeminiResponseIsSentTheOutputThePerRequestCapAffords(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	for _, model := range []func(*testing.T) (Provider, *capVendor){gpt, geminiNeon} {
		owner := trialOwner(t, money, 50_000_000)
		capRequests(t, money, owner, tightRequestCap)
		provider, server := model(t)
		session := pricedSession(t, money, owner, provider, opusPrice)

		stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

		require.NoError(t, err)
		require.EqualValues(t, tightRequestCap, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
		drain(stream)
		require.Equal(t, []any{32_000.0}, server.sentCaps())
	}
}

// A cap that pays for more than the model may write sends what it may write: 128,000 tokens to
// GPT and 65,536 to Gemini.
func TestAnUncappedGPTOrGeminiResponseIsNeverSentMoreThanTheModelMayWrite(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	gptOwner, geminiOwner := trialOwner(t, money, 50_000_000), trialOwner(t, money, 50_000_000)
	capRequests(t, money, gptOwner, roomyRequestCap)
	capRequests(t, money, geminiOwner, roomyRequestCap)
	gptProvider, gptServer := gpt(t)
	geminiProvider, geminiServer := geminiNeon(t)

	created(t, pricedSession(t, money, gptOwner, gptProvider, opusPrice))
	created(t, pricedSession(t, money, geminiOwner, geminiProvider, opusPrice))

	require.Equal(t, []any{128_000.0}, gptServer.sentCaps())
	require.Equal(t, []any{65_536.0}, geminiServer.sentCaps())
}

// GPT takes no max_output_tokens below 16, so a cap that pays for exactly 16 tokens after the
// 5 micros prompt sends GPT those 16.
func TestGPTIsSentAnOutputCapOfExactlyItsMinimum(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 405)
	provider, server := gpt(t)

	created(t, pricedSession(t, money, owner, provider, opusPrice))

	require.Equal(t, []any{16.0}, server.sentCaps())
}

// A cap of 255 micros pays for 10 tokens after the prompt, so GPT is refused for the cap and
// never called.
func TestGPTIsRefusedForTheCapWhenItPaysForFewerTokensThanGPTTakes(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 255)
	provider, server := gpt(t)

	_, err := pricedSession(t, money, owner, provider, opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.ErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "GPT is never called")
}

// Gemini has no minimum, so the cap that leaves GPT refused sends Gemini the 10 tokens it pays for.
func TestGeminiIsSentAnOutputCapBelowGPTsMinimum(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 255)
	provider, server := geminiNeon(t)

	created(t, pricedSession(t, money, owner, provider, opusPrice))

	require.Equal(t, []any{10.0}, server.sentCaps())
}

// A cap of 380 micros pays for 15 output tokens after the prompt, one fewer than GPT takes, so the
// response is refused for the cap and GPT is never called.
func TestAnOutputCapOneTokenBelowWhatGPTTakesIsRefusedForTheCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 380)
	provider, server := gpt(t)

	_, err := pricedSession(t, money, owner, provider, opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.ErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "GPT is never called")
}

// 255 micros of trial credit pay for 10 output tokens after the prompt, fewer than GPT takes, so
// the response is refused for the balance rather than sent 10.
func TestABalanceThatPaysForLessOutputThanGPTTakesIsRefusedForCredit(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 255)
	capRequests(t, money, owner, 800_000)
	provider, server := gpt(t)

	_, err := pricedSession(t, money, owner, provider, opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.ErrorIs(t, err, policy.ErrNoCredits)
	require.NotErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "GPT is never asked")
}

// An unfunded organization's prompt to GPT counts at the cache write rate: 1,000 tokens cost
// 10,000 micros, which leaves 31,600 output tokens under the cap.
func TestAnUnfundedOrganizationsPromptToGPTIsCountedAtTheCacheWriteRate(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	provider, server := gpt(t)

	createdFrom(t, pricedSession(t, money, owner, provider, cacheWritePrice), longPrompt())

	require.Equal(t, []any{31_600.0}, server.sentCaps())
}

// A funded organization's prompt to GPT counts at the input rate: 5,000 micros, which leaves
// 31,800 output tokens.
func TestAFundedOrganizationsPromptToGPTIsCountedAtTheInputRate(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 10_000_000)
	capRequests(t, money, owner, 800_000)
	provider, server := gpt(t)

	createdFrom(t, pricedSession(t, money, owner, provider, cacheWritePrice), longPrompt())

	require.Equal(t, []any{31_800.0}, server.sentCaps())
}

// A prompt to Gemini counts at the input rate, as Google has no cache write rate: 5,000 micros,
// which leaves 31,800 output tokens.
func TestAnUnfundedOrganizationsPromptToGeminiIsCountedAtTheInputRate(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	provider, server := geminiNeon(t)

	createdFrom(t, pricedSession(t, money, owner, provider, cacheWritePrice), longPrompt())

	require.Equal(t, []any{31_800.0}, server.sentCaps())
}

// With no per-request cap, a funded organization's uncapped GPT or Gemini response is sent no
// cap and held for 4,096 output tokens, 102,405 micros with the prompt, as before.
func TestAFundedOrganizationsUncappedGPTOrGeminiResponseIsReservedAsBefore(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	for _, model := range []func(*testing.T) (Provider, *capVendor){gpt, geminiNeon} {
		owner := money.Owner(t, 10_000_000)
		provider, server := model(t)

		stream, err := pricedSession(t, money, owner, provider, opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

		require.NoError(t, err)
		require.EqualValues(t, 102_405, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
		drain(stream)
		require.Equal(t, []any{nil}, server.sentCaps())
	}
}

// Another vendor reached over Chat Completions is sent no cap under a per-request cap, and an
// unfunded organization's response to it is held for 4,096 output tokens, as before.
func TestAnotherChatCompletionsVendorIsSentNoOutputCapUnderAPerRequestCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	server := newCapVendor(t, "max_completion_tokens", chatAnswer)

	stream, err := pricedSession(t, money, owner, mistralOn(t, server.Server), opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.EqualValues(t, 102_405, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
	drain(stream)
	require.Equal(t, []any{nil}, server.sentCaps())
}
