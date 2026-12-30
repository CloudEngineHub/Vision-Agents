//go:build integration

package llmrouter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/gemini"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/mistral"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/openai"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy/policytest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing/failovertest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

const (
	gptModel     = "gpt-6-luna"
	geminiModel  = "gemini-4-neon"
	mistralModel = "mistral-medium-latest"
	opusModel    = "claude-opus-5"
	sonnetModel  = "claude-sonnet-5"
	haikuModel   = "claude-haiku-6"
)

// A per-request cap of 10,000,000 micros pays for more output than any model writes, so the
// cap fitted for a model is its whole default: 64,000 tokens for Claude, 128,000 for GPT,
// 65,536 for Gemini.
const roomyRequestCap = 10_000_000

// A per-request cap of 800,005 micros pays for the 5 micros prompt and then 32,000 output tokens
// at opusPrice, and 16,000 at dearPrice.
const tightRequestCap = 800_005

// dearPrice is $5 a million input tokens and $50 a million output tokens, so a model priced at
// it is fitted to half the output tokens opusPrice is.
var dearPrice = routing.Price{PerMillionInputTokens: 5, PerMillionOutputTokens: 50}

// priceyPrice is $1,000,000 a million input tokens, so the one-token prompt costs more than
// tightRequestCap pays for in all: nothing is left for output.
var priceyPrice = routing.Price{PerMillionInputTokens: 1_000_000, PerMillionOutputTokens: 50}

// tinyRoomPrice is $5 a million input tokens and $80,000 a million output tokens: tightRequestCap
// pays for 10 output tokens after the prompt, fewer than the 16 GPT takes.
var tinyRoomPrice = routing.Price{PerMillionInputTokens: 5, PerMillionOutputTokens: 80_000}

// cheapPrice is $5 a million input tokens and $1 a million output tokens. The most GPT writes,
// 128,000 tokens, costs about 128,000 micros, which a balance of 300,005 pays for, so a hedged
// reply is admitted and its hedge is asked.
var cheapPrice = routing.Price{PerMillionInputTokens: 5, PerMillionOutputTokens: 1}

// scarcePrice is $5 a million input tokens and $400,000 a million output tokens: tightRequestCap
// pays for 2 output tokens after the prompt, and a balance of 300,005 micros for none.
var scarcePrice = routing.Price{PerMillionInputTokens: 5, PerMillionOutputTokens: 400_000}

// hedgedBalance pays for the original's largest response and leaves room for the second model.
const hedgedBalance = 300_005

const (
	// refusedCode is the code of the 404 a refusing vendor answers with.
	refusedCode = "model_not_found"
	// noOtherModel is what the router answers when no fallback is left to ask.
	noOtherModel = "no other model is available"
)

// refusing is a vendor that answers every request with a 404, so a session on it fails over.
func refusing(t *testing.T) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"no","type":"invalid_request_error","code":"` + refusedCode + `"}}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// silent is a vendor that takes every request and says nothing until the request is given up
// or the test ends.
func silent(t *testing.T) *httptest.Server {
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-ended:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(ended) })
	return server
}

// A model of the real router under test: the vendor that serves it and what it is priced at.
type vendorModel struct {
	provider, model string
	price           routing.Price
	by              Provider
	ignoresTools    bool
}

func gptAt(t *testing.T, server *httptest.Server, price routing.Price) vendorModel {
	return vendorModel{provider: openai.ProviderName, model: gptModel, price: price, by: gptOn(t, server)}
}

func geminiAt(t *testing.T, server *httptest.Server, price routing.Price) vendorModel {
	return vendorModel{provider: gemini.ProviderName, model: geminiModel, price: price, by: geminiOn(t, server)}
}

func mistralAt(t *testing.T, server *httptest.Server, price routing.Price) vendorModel {
	return vendorModel{provider: mistral.ProviderName, model: mistralModel, price: price, by: mistralOn(t, server)}
}

func claudeAt(t *testing.T, server *claudeServer, model string, price routing.Price) vendorModel {
	return vendorModel{provider: anthropic.ProviderName, model: model, price: price, by: claudeOn(t, server, model)}
}

// routed starts a session of the real router for owner's organization, through the real enforcer.
// The first of models is the session's own model and the rest are the other candidates of its
// target. A reply that says nothing for hedge is asked of the next candidate too; a hedge of 0
// turns that off.
func routed(t *testing.T, money *policytest.Money, owner routing.Owner, hedge time.Duration, models ...vendorModel) *Session {
	registry := NewRegistry()
	byModel := map[string]Provider{}
	var config routing.ModalityConfig
	var members []string
	for _, candidate := range models {
		config.Providers = append(config.Providers, routing.ProviderConfig{
			Provider: candidate.provider, Model: candidate.model, Languages: []string{"en"}, Price: candidate.price, IgnoresTools: candidate.ignoresTools,
		})
		members = append(members, candidate.provider+"/"+candidate.model)
		byModel[candidate.provider+"/"+candidate.model] = candidate.by
		registry.Register(candidate.provider, func(spec routing.Spec) (Provider, error) {
			return byModel[candidate.provider+"/"+spec.Model], nil
		})
	}
	config.Aliases = map[string]routing.Alias{"target": {Prefer: members[0], Only: members}}
	router, err := New(Options{Config: config, Registry: registry, Gate: money.Enforcer, Writer: money.Writer, ReplyHedge: hedge})
	require.NoError(t, err)
	t.Cleanup(router.Close)
	session, err := router.Start(routing.WithAttribution(t.Context(), owner.Attribution), Request{CustomerID: owner.CustomerID, Target: "target"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// cappedOwner is a trial organization on a tier whose per-request cap is micros.
func cappedOwner(t *testing.T, money *policytest.Money, micros int64) routing.Owner {
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, micros)
	return owner
}

// asked asks session for the response params describe, read to its end.
func asked(t *testing.T, session *Session, params llm.ResponseParams) {
	params.ID = "r1"
	params.Input = prompt()
	stream, err := session.Create(context.Background(), params)
	require.NoError(t, err)
	drain(stream)
}

// transfer is a tool. A response that offers tools is asked of the other candidates before a model
// that ignores tools.
var transfer = []llm.Tool{{Name: "transfer", Description: "Transfers the call", Parameters: map[string]any{"type": "object"}}}

// A fallback is sent the caller's response fitted to its own model: what that model's prices
// let the per-request cap pay for after the prompt, not the cap fitted for the model that failed.

func TestAClaudeFallbackOfAGPTIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{16_000}, claudeVendor.sentCaps(), "32,000 is what the cap pays for at GPT's prices")
}

func TestAClaudeFallbackOfAFundedGPTIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 50_000_000)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{16_000}, claudeVendor.sentCaps())
}

func TestAClaudeFallbackOfAGeminiIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, geminiAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{16_000}, claudeVendor.sentCaps())
}

func TestAChatCompletionsFallbackOfAGPTIsSentNoCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	chat := newCapVendor(t, "max_completion_tokens", chatAnswer)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), mistralAt(t, chat.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{nil}, chat.sentCaps())
}

func TestAChatCompletionsFallbackOfAGeminiIsSentNoCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	chat := newCapVendor(t, "max_completion_tokens", chatAnswer)
	session := routed(t, money, owner, 0, geminiAt(t, refusing(t), opusPrice), mistralAt(t, chat.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{nil}, chat.sentCaps())
}

func TestAGPTFallbackOfAClaudeIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{16_000.0}, responses.sentCaps(), "32,000 is what the cap pays for at Claude's prices")
}

func TestAGeminiFallbackOfAClaudeIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	chat := newCapVendor(t, "max_completion_tokens", chatAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), geminiAt(t, chat.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{16_000.0}, chat.sentCaps())
}

func TestAGPTFallbackOfAClaudeIsNeverSentMoreThanItsModelWrites(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, roomyRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{128_000.0}, responses.sentCaps())
}

// A Claude that fails over to another Claude at the same prices is sent the cap its parent was
// fitted to.
func TestAClaudeFallbackOfAClaudeIsSentTheCapItsParentWasFitted(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), claudeAt(t, claudeVendor, sonnetModel, opusPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{32_000}, claudeVendor.sentCaps())
}

func TestAFallbackIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{MaxOutputTokens: 7_000})

	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

func TestAClaudeFallbackWithNoPerRequestCapIsSentItsDefaultCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{64_000}, claudeVendor.sentCaps())
}

func TestAGPTFallbackWithNoPerRequestCapIsSentNoCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []any{nil}, responses.sentCaps())
}

// The balance is 300,005 micros, which pays for the prompt and 6,000 output tokens at dearPrice,
// less than the per-request cap pays for.
func TestAFallbackOfAnUnfundedOrganizationIsFittedToItsBalanceToo(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, hedgedBalance)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{})

	require.Equal(t, []float64{6_000}, claudeVendor.sentCaps(), "16,000 is what the per-request cap pays for")
}

// A response that offers tools is asked of the other candidates before a model that ignores them.
// The candidate is therefore asked first, before the session's own model.

func TestAClaudeCandidateAskedBeforeAGPTIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, refusing(t), opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Tools: transfer})

	require.Equal(t, []float64{15_998}, claudeVendor.sentCaps(), "the tool's 105 micros of prompt leave 2 tokens less than 16,000")
}

func TestAChatCompletionsCandidateAskedBeforeAGPTIsSentNoCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	chat := newCapVendor(t, "max_completion_tokens", chatAnswer)
	parent := gptAt(t, refusing(t), opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, mistralAt(t, chat.Server, dearPrice))

	asked(t, session, llm.ResponseParams{Tools: transfer})

	require.Equal(t, []any{nil}, chat.sentCaps())
}

func TestACandidateAskedBeforeAGPTIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, refusing(t), opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Tools: transfer, MaxOutputTokens: 7_000})

	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

func TestACandidateAskedBeforeAGPTWithNoPerRequestCapIsSentItsDefaultCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, refusing(t), opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Tools: transfer})

	require.Equal(t, []float64{64_000}, claudeVendor.sentCaps())
}

// A reply that says nothing for 20 ms is asked of the other candidate as well. That candidate is
// sent the caller's response fitted to its own model. The session's own model is sent the cap
// fitted to it.

const hedgeAfter = 20 * time.Millisecond

func TestAClaudeHedgeOfAGPTIsSentTheOutputItsOwnPricesAfford(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.Equal(t, []float64{16_000}, claudeVendor.sentCaps(), "32,000 is what the cap pays for at GPT's prices")
}

func TestAChatCompletionsHedgeOfAGPTIsSentNoCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	chat := newCapVendor(t, "max_completion_tokens", chatAnswer)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), mistralAt(t, chat.Server, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.Equal(t, []any{nil}, chat.sentCaps())
}

func TestAHedgeIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose, MaxOutputTokens: 7_000})

	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

func TestAClaudeHedgeWithNoPerRequestCapIsSentItsDefaultCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.Equal(t, []float64{64_000}, claudeVendor.sentCaps())
}

func TestAHedgeOfAnUnfundedOrganizationIsFittedToItsBalanceToo(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, hedgedBalance)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), cheapPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.Equal(t, []float64{6_000}, claudeVendor.sentCaps(), "16,000 is what the per-request cap pays for")
}

// The session's own attempt of a hedged reply is sent the cap fitted to its model, as an
// unhedged one is.
func TestAHedgedRepliesOwnAttemptIsSentTheCapFittedToItsModel(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, time.Minute, gptAt(t, responses.Server, opusPrice), claudeAt(t, newClaudeServer(t), opusModel, dearPrice))

	asked(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.Equal(t, []any{32_000.0}, responses.sentCaps())
}

// A fallback or hedge model whose prices leave no room for output under the per-request cap is not
// asked. The session's own model is refused by its reservation instead.

// askedForAnswer asks session for the response params describe and returns the text the caller
// reads, or the error it is answered with.
func askedForAnswer(t *testing.T, session *Session, params llm.ResponseParams) (string, error) {
	params.ID = "r1"
	params.Input = prompt()
	// The deadline keeps a hedge that never answers from hanging the test: it fails with the
	// deadline error instead.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stream, err := session.Create(ctx, params)
	if err != nil {
		return "", err
	}
	return drain(stream).OutputText, nil
}

// slowed is a vendor that answers as server does, once delay has passed.
func slowed(t *testing.T, server *httptest.Server, delay time.Duration) *httptest.Server {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
			server.Config.Handler.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	return slow
}

// childSessions is how many sessions of other models session still holds open.
func childSessions(session *Session) int {
	session.mu.Lock()
	defer session.mu.Unlock()
	return len(session.children)
}

// fallbackOutOfRoom asks for a response whose only fallback has no room for output, and returns
// the error the caller is answered and the fallback's vendor.
func fallbackOutOfRoom(t *testing.T) (*claudeServer, *Session, error) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))
	_, err := askedForAnswer(t, session, llm.ResponseParams{})
	return claudeVendor, session, err
}

func TestAClaudeFallbackWhosePromptCostsThePerRequestCapIsNotAsked(t *testing.T) {
	claudeVendor, session, _ := fallbackOutOfRoom(t)

	require.Empty(t, claudeVendor.sentCaps(), "the fallback is never asked")
	require.Zero(t, childSessions(session), "the fallback's session is let go of")
}

func TestAFallbackWithNoRoomLeavesTheSessionsOwnFailureAsTheAnswer(t *testing.T) {
	_, _, err := fallbackOutOfRoom(t)

	require.ErrorContains(t, err, refusedCode, "the failure of the model that was asked")
	require.ErrorContains(t, err, noOtherModel)
	require.NotErrorIs(t, err, policy.ErrSystemLimit)
}

func TestAGPTFallbackWithFewerThanItsMinimumOutputTokensAffordableIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, tinyRoomPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.ErrorContains(t, err, noOtherModel)
	require.Empty(t, responses.sentCaps(), "the 10 tokens the cap pays for are fewer than GPT takes")
}

func TestACandidateAfterOneWithNoRoomIsAskedWithItsOwnFit(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	skipped, asked := newClaudeServer(t), newClaudeServer(t)
	session := routed(t, money, owner, 0,
		gptAt(t, refusing(t), opusPrice), claudeAt(t, skipped, sonnetModel, priceyPrice), claudeAt(t, asked, haikuModel, dearPrice))
	failovers := failovertest.Of(t, anthropic.ProviderName)

	answer, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.NoError(t, err)
	require.Equal(t, "hi", answer)
	require.Empty(t, skipped.sentCaps())
	require.Equal(t, []float64{16_000}, asked.sentCaps())
	require.Equal(t, failovers, failovertest.Of(t, anthropic.ProviderName), "a vendor that was not asked did not fail")
}

func TestAClaudeHedgeWhosePromptCostsThePerRequestCapIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	original := newCapVendor(t, "max_output_tokens", responsesAnswer)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, slowed(t, original.Server, 10*hedgeAfter), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.NoError(t, err)
	require.Equal(t, []any{32_000.0}, original.sentCaps(), "the original goes on alone")
	require.Empty(t, claudeVendor.sentCaps())
	require.Zero(t, childSessions(session), "the hedge's session is let go of")
}

func TestAHedgeWithNoRoomLeavesTheOriginalsFailureAsTheAnswer(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, slowed(t, refusing(t), 10*hedgeAfter), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.ErrorContains(t, err, refusedCode, "the failure of the original")
	require.NotErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, claudeVendor.sentCaps())
}

// askAnother, which the hedge race calls, answers a hedge with no room with an error, no stream and
// no release func, and leaves the request unmarked as hedged. The test calls it directly; the race
// is covered by TestAHedgeWithNoRoomLeavesTheOriginalsFailureAsTheAnswer.
func TestAHedgeWithNoRoomIsAnErrorNotAnEmptyStream(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))
	admission, err := money.Enforcer.Admit(t.Context(), owner)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), admissionKey{}, admission), 30*time.Second)
	defer cancel()
	second := &hedgeAttempt{hedging: &hedging{id: "r1"}}

	stream, release, err := session.askAnother(ctx, llm.ResponseParams{ID: "r1", Input: prompt(), Purpose: replyPurpose}, second, nil)

	require.ErrorContains(t, err, "no room under the per-request limit")
	require.Nil(t, stream)
	require.Nil(t, release)
	_, _, hedged := second.outcome()
	require.False(t, hedged, "a request nobody was asked again is not marked as hedged")
	require.Empty(t, claudeVendor.sentCaps())
	require.Zero(t, childSessions(session), "the hedge's session is let go of")
}

// A request that was never asked twice is not tagged as a hedged one.
func TestARowOfAHedgeThatWasNotAskedIsNotTaggedHedged(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	original := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, slowed(t, original.Server, 10*hedgeAfter), opusPrice), claudeAt(t, newClaudeServer(t), sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose})
	require.NoError(t, err)

	var rows []store.Request
	require.Eventually(t, func() bool {
		rows = nil
		require.NoError(t, money.Store.GlobalDB().NewSelect().Model(&rows).Where("customer_id = ?", owner.CustomerID).Scan(t.Context()))
		return len(rows) == 1
	}, 5*time.Second, 10*time.Millisecond, "the original's row is recorded")
	require.NotContains(t, rows[0].Attributes, routing.AttributeHedge)
}

func TestAClaudeCandidateAskedBeforeAGPTWhosePromptCostsThePerRequestCapIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, responses.Server, opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Tools: transfer})

	require.NoError(t, err)
	require.Empty(t, claudeVendor.sentCaps())
	require.Zero(t, childSessions(session), "the candidate's session is let go of")
	require.Equal(t, []any{31_997.0}, responses.sentCaps(), "the session's own model answers, fitted as when nothing was passed over")
}

// A cap the caller set is sent as it is to a model with no room under the limit, as before.

func TestAFallbackWithNoRoomIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{MaxOutputTokens: 7_000})

	require.NoError(t, err)
	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

func TestAGPTFallbackWithNoRoomIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, tinyRoomPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{MaxOutputTokens: 7_000})

	require.NoError(t, err)
	require.Equal(t, []any{7_000.0}, responses.sentCaps())
}

func TestAHedgeWithNoRoomIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, silent(t), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose, MaxOutputTokens: 7_000})

	require.NoError(t, err)
	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

func TestACandidateAskedBeforeAGPTWithNoRoomIsSentTheCapTheCallerSet(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := cappedOwner(t, money, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, refusing(t), opusPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Tools: transfer, MaxOutputTokens: 7_000})

	require.NoError(t, err)
	require.Equal(t, []float64{7_000}, claudeVendor.sentCaps())
}

// A balance that pays for fewer output tokens than a model takes leaves that model no room, as a
// per-request limit that does not does. The balances below are in micros, at the prices of each
// test's models: dearPrice charges 50 micros for an output token, cheapPrice 1.

// thinBalance pays for the 5 micros prompt and 25 output tokens at cheapPrice, which the
// session's own model needs, and for no output token at dearPrice.
const thinBalance = 30

func TestAClaudeFallbackOfAnUnfundedOrganizationWhoseBalanceAffordsNoOutputIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, thinBalance)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), cheapPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.ErrorContains(t, err, noOtherModel)
	require.Empty(t, claudeVendor.sentCaps(), "16,000 is what the per-request cap pays for, which the balance does not")
}

// The balance is 300,005 micros, below the 800,005 limit. The limit pays for 2 output tokens at
// scarcePrice and the balance for none, so the hedge has no room.
func TestAClaudeHedgeOfAnUnfundedOrganizationWhoseBalanceAffordsNoOutputIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, hedgedBalance)
	capRequests(t, money, owner, tightRequestCap)
	original := newCapVendor(t, "max_output_tokens", responsesAnswer)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, slowed(t, original.Server, 10*hedgeAfter), cheapPrice), claudeAt(t, claudeVendor, opusModel, scarcePrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.NoError(t, err)
	require.Equal(t, []any{128_000.0}, original.sentCaps(), "the original goes on alone")
	require.Empty(t, claudeVendor.sentCaps(), "2 tokens is what the per-request cap pays for, which the balance does not")
}

func TestAClaudeCandidateAskedBeforeAGPTOfAnUnfundedOrganizationWhoseBalanceAffordsNoOutputIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, hedgedBalance)
	capRequests(t, money, owner, tightRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	claudeVendor := newClaudeServer(t)
	parent := gptAt(t, responses.Server, cheapPrice)
	parent.ignoresTools = true
	session := routed(t, money, owner, 0, parent, claudeAt(t, claudeVendor, opusModel, scarcePrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Tools: transfer})

	require.NoError(t, err)
	require.Empty(t, claudeVendor.sentCaps())
	require.Equal(t, []any{128_000.0}, responses.sentCaps(), "the session's own model answers, fitted as when nothing was passed over")
}

// A balance below the per-request limit that pays for 5 output tokens, fewer than the 16 GPT
// takes, leaves GPT no room, though the limit alone pays for many more.
func TestAGPTFallbackOfAnUnfundedOrganizationWhoseBalanceAffordsFewerThanItsMinimumIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 400_005)
	capRequests(t, money, owner, roomyRequestCap)
	responses := newCapVendor(t, "max_output_tokens", responsesAnswer)
	session := routed(t, money, owner, 0, claudeAt(t, &claudeServer{Server: refusing(t)}, opusModel, opusPrice), gptAt(t, responses.Server, tinyRoomPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.ErrorContains(t, err, noOtherModel)
	require.Empty(t, responses.sentCaps(), "400,005 micros pay for 5 output tokens at tinyRoomPrice, under GPT's minimum of 16")
}

// A funded organization may take its balance below zero, so the same balance leaves the fallback
// the room the per-request limit pays for.
func TestAFallbackOfAFundedOrganizationWithAThinBalanceIsSentTheCapThePerRequestLimitPaysFor(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, thinBalance)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), cheapPrice), claudeAt(t, claudeVendor, opusModel, dearPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.NoError(t, err)
	require.Equal(t, []float64{16_000}, claudeVendor.sentCaps())
}

// The session's own model is refused by its reservation for the balance, as before.
func TestAnUnfundedOrganizationWhoseBalanceAffordsNoOutputIsRefusedForCreditOnItsOwnModel(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, thinBalance)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, claudeAt(t, claudeVendor, opusModel, dearPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.ErrorIs(t, err, policy.ErrNoCredits)
	require.Empty(t, claudeVendor.sentCaps())
}

// A funded organization is held to the per-request limit too, so a fallback whose prompt alone
// costs it is not asked.
func TestAClaudeFallbackWhosePromptCostsThePerRequestCapOfAFundedOrganizationIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 50_000_000)
	capRequests(t, money, owner, tightRequestCap)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, 0, gptAt(t, refusing(t), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{})

	require.ErrorContains(t, err, noOtherModel)
	require.Empty(t, claudeVendor.sentCaps())
}

func TestAClaudeHedgeWhosePromptCostsThePerRequestCapOfAFundedOrganizationIsNotAsked(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 50_000_000)
	capRequests(t, money, owner, tightRequestCap)
	original := newCapVendor(t, "max_output_tokens", responsesAnswer)
	claudeVendor := newClaudeServer(t)
	session := routed(t, money, owner, hedgeAfter, gptAt(t, slowed(t, original.Server, 10*hedgeAfter), opusPrice), claudeAt(t, claudeVendor, sonnetModel, priceyPrice))

	_, err := askedForAnswer(t, session, llm.ResponseParams{Purpose: replyPurpose})

	require.NoError(t, err)
	require.Empty(t, claudeVendor.sentCaps())
}
