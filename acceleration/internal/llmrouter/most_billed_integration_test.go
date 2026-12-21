//go:build integration

package llmrouter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm/anthropic"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy/policytest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// claudeServer is the Messages API, answering every request with a short answer and keeping the
// max_tokens each one was sent with.
type claudeServer struct {
	*httptest.Server
	mu   sync.Mutex
	caps []float64
}

func newClaudeServer(t *testing.T) *claudeServer {
	server := &claudeServer{}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens float64 `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		server.mu.Lock()
		server.caps = append(server.caps, body.MaxTokens)
		server.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, claudeAnswer("hi", 1, 1))
	}))
	t.Cleanup(server.Close)
	return server
}

func (c *claudeServer) sentCaps() []float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]float64(nil), c.caps...)
}

// trialOwner is an app of an organization that has trial credit (in micros) and no paid credit,
// after the enforcer has read it.
func trialOwner(t *testing.T, money *policytest.Money, micros int64) routing.Owner {
	owner := money.Owner(t, 0)
	money.Usage.Trial(t, owner.Attribution.OrganizationID, micros)
	require.Eventually(t, func() bool { return money.Spend(t, owner) == nil }, 5*time.Second, 5*time.Millisecond,
		"the trial credit is read")
	return owner
}

// pricedSession is a session over provider, priced as price, admitting and reserving for owner
// through the real enforcer.
func pricedSession(t *testing.T, money *policytest.Money, owner routing.Owner, provider Provider, price routing.Price) *Session {
	config := routing.ProviderConfig{Provider: "stub", Model: "reserved", Price: price}
	prices, err := routing.Prices(routing.Config{routing.LLM: {Providers: []routing.ProviderConfig{config}}}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	session := newSession(provider, config, owner, money.Recorder(routing.LLM, prices), nil)
	session.admit = money.Enforcer.Admit
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func claude(t *testing.T, server *claudeServer) Provider {
	return claudeOn(t, server, opusModel)
}

// claudeOn is the Claude model at server.
func claudeOn(t *testing.T, server *claudeServer, model string) Provider {
	provider, err := Started(anthropic.New(anthropic.Options{Model: model, APIKey: "test", BaseURL: server.URL}))
	require.NoError(t, err)
	return provider
}

// A million output tokens cost $1: 6,000 micros of trial credit pay for the 4,096 tokens held
// for a response with no cap, and not for the 64,000 Claude is sent.
func TestAnUncappedClaudeResponseIsReservedForTheCapItIsSent(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 6_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), routing.Price{PerMillionOutputTokens: 1})

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})
	require.ErrorIs(t, err, policy.ErrNoCredits, "64,000 tokens cost more than the trial credit")
	require.Empty(t, server.sentCaps(), "Claude is never asked")

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt(), MaxOutputTokens: 5_000})
	require.NoError(t, err, "a cap the credit covers is admitted")
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{5_000}, server.sentCaps())
}

// A provider that says nothing of what it sends is still reserved for 4,096 output tokens.
func TestAnUncappedResponseOfAnotherProviderIsReservedAsBefore(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 6_000)
	provider := newStubLLM()
	session := pricedSession(t, money, owner, provider, routing.Price{PerMillionOutputTokens: 1})

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})
	require.NoError(t, err)
	require.Len(t, provider.asked, 1)

	_, err = session.Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt()})
	require.ErrorIs(t, err, policy.ErrNoCredits, "a second 4,096 tokens held does not fit beside the first")
}

// Claude may write the whole prompt to its cache, at the write rate, even though the input rate
// here is zero. 10,000 tokens written cost 10,000 micros, which is more than the 5,000 micros of
// trial credit.
func TestAPromptClaudeMayWriteToItsCacheIsReservedAtTheWriteRate(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 5_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), routing.Price{PerMillionCacheWriteInputTokens: 1})
	params := llm.ResponseParams{ID: "r1", Instructions: strings.Repeat("abcd", 10_000), Input: prompt(), MaxOutputTokens: 16}

	_, err := session.Create(context.Background(), params)

	require.ErrorIs(t, err, policy.ErrNoCredits)
	require.Empty(t, server.sentCaps(), "Claude is never asked")
}

// A prompt is reserved for a provider that does not know the most it may bill too: 10,000 prompt
// tokens at $1 a million cost 10,000 micros, more than 5,000 micros of trial credit.
func TestThePromptOfAnotherProvidersResponseIsReserved(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 5_000)
	provider := newStubLLM()
	session := pricedSession(t, money, owner, provider, routing.Price{PerMillionInputTokens: 1})

	_, err := session.Create(context.Background(), llm.ResponseParams{
		ID: "r1", Input: []llm.Message{{Role: llm.User, Content: strings.Repeat("abcd", 10_000)}}, MaxOutputTokens: 16,
	})

	require.ErrorIs(t, err, policy.ErrNoCredits)
	require.Empty(t, provider.asked)
}

// With no usage service no organization counts as unfunded, so an uncapped Claude response is
// reserved as on main: its 4,096 output tokens at $25 a million (102,405 micros with the prompt)
// leave the next call room under a $0.20 limit, where the 64,000 Claude is sent would not.
func TestAnUncappedClaudeResponseIsReservedAsBeforeWithNoUsageService(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed", func(settings *policy.Settings) { settings.Usage = nil })
	stamp := uuid.NewString()
	app, organization := "app-"+stamp, "org-"+stamp
	require.NoError(t, money.Store.Organizations.Upsert(t.Context(), &store.Organization{ID: organization, Name: organization, Tier: usage.DefaultTier}))
	require.NoError(t, money.Store.Apps.Upsert(t.Context(), &store.App{ID: app, OrganizationID: organization, Name: app}))
	limit := store.Limit{
		Subject: usage.SubjectApp, Level: store.LevelApp, OrganizationID: organization, AppID: app,
		Interval: usage.Daily, LimitMicros: 200_000, UpdatedBy: "test",
	}
	require.NoError(t, money.Store.Limits.Insert(t.Context(), &limit, store.LimitAudit{CustomerID: app, Source: store.AuditSourceAPI}))
	owner := routing.Owner{CustomerID: app, Attribution: routing.Attribution{OrganizationID: organization}}
	money.Enforcer.Join(t.Context(), app, organization)
	require.Eventually(t, func() bool {
		admission, err := money.Enforcer.Admit(t.Context(), owner)
		return err == nil && admission.Limits != nil
	}, 5*time.Second, 10*time.Millisecond, "the account is read")
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})
	require.NoError(t, err)

	require.NoError(t, money.Spend(t, owner), "the next call fits under the limit beside the hold")
	require.Equal(t, "hi", drain(stream).OutputText)
}
