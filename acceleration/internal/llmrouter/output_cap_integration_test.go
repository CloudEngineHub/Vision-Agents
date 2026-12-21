//go:build integration

package llmrouter

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy/policytest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
)

// The prices in these tests are $5 a million input tokens and $25 a million output tokens, so
// one output token costs 25 micros and the one-token prompt 5 micros.
var opusPrice = routing.Price{PerMillionInputTokens: 5, PerMillionOutputTokens: 25}

// capRequests puts the owner's organization on a tier whose per-request cost limit is micros,
// and waits until the enforcer has read it.
func capRequests(t *testing.T, money *policytest.Money, owner routing.Owner, micros int64) {
	organization := owner.Attribution.OrganizationID
	tier := "capped-" + organization
	money.Usage.SetTier(t, usage.Tier{Name: tier, FailMode: usage.FailClosed, Limits: usage.Limits{MaxRequestCostMicros: new(micros)}})
	_, err := money.Store.Organizations.SetTier(t.Context(), organization, tier)
	require.NoError(t, err)
	money.Enforcer.DropTier(organization, tier)
	require.Eventually(t, func() bool {
		admission, err := money.Enforcer.Admit(t.Context(), owner)
		return err == nil && admission.Limits != nil && admission.Limits.MaxRequestCostMicros != nil &&
			*admission.Limits.MaxRequestCostMicros == micros
	}, 5*time.Second, 10*time.Millisecond, "the tier's cap is read")
}

// longPrompt is 1,000 prompt tokens, which cost 5,000 micros at the input rate.
func longPrompt() []llm.Message {
	return []llm.Message{{Role: llm.User, Content: strings.Repeat("abcd", 1_000)}}
}

// A per-request cap of 800,005 micros pays for exactly 32,000 output tokens after the 5 micros
// prompt, so Claude is sent that instead of its default 64,000, and that is what is held.
func TestAnUncappedClaudeResponseIsSentTheOutputThePerRequestCapAffords(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, tightRequestCap)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.EqualValues(t, tightRequestCap, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{32_000}, server.sentCaps())
}

// An organization with paid credit gets a cap too: 800,000 micros pay for 31,999 output tokens
// after the prompt, 799,980 micros in all.
func TestAFundedOrganizationsUncappedClaudeResponseIsSentTheOutputThePerRequestCapAffords(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 10_000_000)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.EqualValues(t, 799_980, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{31_999}, server.sentCaps())
}

// A cap that pays for more than Claude's default 64,000 output tokens leaves the default as it is.
func TestAnUncappedClaudeResponseIsNeverSentMoreThanItsDefaultCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, roomyRequestCap)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.EqualValues(t, 1_600_005, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{64_000}, server.sentCaps())
}

// A prompt that alone costs more than the per-request cap leaves no output to send, and is
// refused for the cap as before.
func TestAPromptThatCostsMoreThanThePerRequestCapIsRefused(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 1_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: longPrompt()})

	require.ErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "Claude is never asked")
}

// A cap the caller set is never lowered: 50,000 output tokens cost more than the per-request cap
// and are refused, and 1,000 are sent as they are.
func TestACallersOwnOutputCapIsNeverLowered(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt(), MaxOutputTokens: 50_000})
	require.ErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "Claude is never asked")

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt(), MaxOutputTokens: 1_000})
	require.NoError(t, err)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{1_000}, server.sentCaps())
}

// With no per-request cap, an unfunded organization's uncapped Claude response is held for the
// 64,000 output tokens Claude is sent, and a funded one's for 4,096, as before.
func TestAnUncappedClaudeResponseWithNoPerRequestCapIsReservedAsBefore(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	trial := trialOwner(t, money, 50_000_000)
	funded := money.Owner(t, 10_000_000)
	server := newClaudeServer(t)

	stream, err := pricedSession(t, money, trial, claude(t, server), opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})
	require.NoError(t, err)
	require.EqualValues(t, 1_600_005, money.Enforcer.Held(trial.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)

	stream, err = pricedSession(t, money, funded, claude(t, server), opusPrice).Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt()})
	require.NoError(t, err)
	require.EqualValues(t, 102_405, money.Enforcer.Held(funded.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{64_000, 64_000}, server.sentCaps())
}

// An unfunded organization's balance lowers the cap too, after what its other responses hold:
// 600,010 micros of trial credit less 100,005 held for a response capped at 4,000 output tokens
// pay for exactly 20,000 output tokens after the prompt, under a per-request cap that pays for
// 31,999.
func TestAnUnfundedOrganizationsUncappedClaudeResponseIsSentTheOutputItsBalanceAffords(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 600_010)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)
	first, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt(), MaxOutputTokens: 4_000})
	require.NoError(t, err)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r2", Input: prompt()})

	require.NoError(t, err)
	require.EqualValues(t, 600_010, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, "hi", drain(first).OutputText)
	require.Equal(t, []float64{4_000, 20_000}, server.sentCaps())
}

// A funded organization's balance does not lower the cap: with 500,000 micros it is still sent
// what the per-request cap affords, since a funded organization may take its balance below zero.
func TestAFundedOrganizationsBalanceDoesNotLowerTheOutputItIsSent(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := money.Owner(t, 500_000)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{31_999}, server.sentCaps())
}

// The output an unfunded organization is sent leaves room for its whole prompt to be written to
// Claude's cache, at the write rate: the 1,000 prompt tokens cost 10,000 micros that way, which
// leaves exactly 31,600 output tokens under the cap. A funded organization's prompt is counted at
// the input rate, 5,000 micros, which leaves 31,800.
func TestTheOutputClaudeIsSentLeavesRoomForThePromptAsItIsReserved(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	trial := trialOwner(t, money, 50_000_000)
	funded := money.Owner(t, 10_000_000)
	capRequests(t, money, trial, 800_000)
	capRequests(t, money, funded, 800_000)
	server := newClaudeServer(t)
	price := routing.Price{PerMillionInputTokens: 5, PerMillionCacheWriteInputTokens: 10, PerMillionOutputTokens: 25}

	stream, err := pricedSession(t, money, trial, claude(t, server), price).Create(context.Background(), llm.ResponseParams{ID: "r1", Input: longPrompt()})
	require.NoError(t, err)
	require.EqualValues(t, 800_000, money.Enforcer.Held(trial.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)

	stream, err = pricedSession(t, money, funded, claude(t, server), price).Create(context.Background(), llm.ResponseParams{ID: "r2", Input: longPrompt()})
	require.NoError(t, err)
	require.EqualValues(t, 800_000, money.Enforcer.Held(funded.Attribution.OrganizationID).BalanceMicros)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{31_600, 31_800}, server.sentCaps())
}

// A prompt that costs more than an unfunded organization's balance, and less than the
// per-request cap, is refused for the balance.
func TestAPromptAnUnfundedOrganizationsBalanceDoesNotCoverIsRefusedForCredit(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 1_000)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: longPrompt()})

	require.ErrorIs(t, err, policy.ErrNoCredits)
	require.NotErrorIs(t, err, policy.ErrSystemLimit)
	require.Empty(t, server.sentCaps(), "Claude is never asked")
}

// A provider the router sends no output cap to is sent none under a per-request cap either, and
// is held for 4,096 output tokens as before.
func TestAProviderSentNoOutputCapIsSentNoneUnderAPerRequestCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	provider := newStubLLM()
	session := pricedSession(t, money, owner, provider, opusPrice)

	_, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.Len(t, provider.asked, 1)
	require.Zero(t, provider.asked[0].MaxOutputTokens)
	require.EqualValues(t, 102_405, money.Enforcer.Held(owner.Attribution.OrganizationID).BalanceMicros)
}

// A customer's own model bills nothing, so its default output cap is sent as it is under a
// per-request cap.
func TestACustomersOwnModelIsSentItsDefaultOutputCap(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed")
	owner := trialOwner(t, money, 50_000_000)
	capRequests(t, money, owner, 800_000)
	server := newClaudeServer(t)
	config := routing.ProviderConfig{Provider: routing.CustomProvider, Model: "reserved", Price: opusPrice}
	prices, err := routing.Prices(routing.Config{routing.LLM: {Providers: []routing.ProviderConfig{config}}}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	session := newSession(claude(t, server), config, owner, money.Recorder(routing.LLM, prices), nil)
	session.admit = money.Enforcer.Admit
	t.Cleanup(func() { _ = session.Close() })

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{64_000}, server.sentCaps())
}

// With limits off no tier is read, so Claude is sent its default output cap.
func TestAnUncappedClaudeResponseIsSentItsDefaultCapWithLimitsOff(t *testing.T) {
	money := policytest.Start(t, "llmrouter_billed", func(settings *policy.Settings) { settings.Mode = config.LimitsOff })
	stamp := uuid.NewString()
	app, organization := "app-"+stamp, "org-"+stamp
	require.NoError(t, money.Store.Organizations.Upsert(t.Context(), &store.Organization{ID: organization, Name: organization, Tier: usage.DefaultTier}))
	require.NoError(t, money.Store.Apps.Upsert(t.Context(), &store.App{ID: app, OrganizationID: organization, Name: app}))
	owner := routing.Owner{CustomerID: app, Attribution: routing.Attribution{OrganizationID: organization}}
	server := newClaudeServer(t)
	session := pricedSession(t, money, owner, claude(t, server), opusPrice)

	stream, err := session.Create(context.Background(), llm.ResponseParams{ID: "r1", Input: prompt()})

	require.NoError(t, err)
	require.Equal(t, "hi", drain(stream).OutputText)
	require.Equal(t, []float64{64_000}, server.sentCaps())
}
