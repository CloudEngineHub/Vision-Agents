//go:build integration

package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type PoliciesSuite struct {
	RouterSuite
}

func TestPoliciesSuite(t *testing.T) {
	runSuite(t, new(PoliciesSuite))
}

// SetupTest gives every test an app of its own, because an app has one policy.
func (s *PoliciesSuite) SetupTest() {
	s.useApp(s.data.createApp())
}

func (s *PoliciesSuite) TestAnAppPolicyIsStoredAndReadBack() {
	stored := s.put(map[string]any{"prompt_injection": true})
	s.Require().NotNil(stored.PromptInjection)

	var read Policy
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Require().NotNil(read.PromptInjection)
	s.True(*read.PromptInjection)
	s.Nil(read.Budget, "a policy reads back no budget")
}

func (s *PoliciesSuite) TestAFailClosedScreenIsStoredAndReadBack() {
	var unset Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &unset))
	s.Nil(unset.PromptInjectionFailClosed, "a policy that never set it fails open")

	s.put(map[string]any{"prompt_injection": true, "prompt_injection_fail_closed": true})

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Require().NotNil(read.PromptInjectionFailClosed)
	s.True(*read.PromptInjectionFailClosed)
}

func (s *PoliciesSuite) TestAPolicyBudgetIsRefused() {
	for _, path := range []string{"/v1/policies/app", "/v1/policies/organization"} {
		status, body := s.serverClient.call(http.MethodPut, path,
			map[string]any{"budget": map[string]any{"limit_micros": 1_000, "interval": "daily"}, "prompt_injection": true})

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(string(body), `"code":"`+codeBudgetMoved+`"`, path)
		s.Contains(string(body), "/v1/spend/limits", path)
	}
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.PromptInjection, "nothing of a refused policy is written")
}

func (s *PoliciesSuite) TestOnlyTheAppsOwnBackendMaySetItsPolicy() {
	s.assertPosture(serverOnly, func(as *testClient) int {
		return as.do(http.MethodPut, "/v1/policies/app", map[string]any{"prompt_injection": true}, nil)
	})
}

func (s *PoliciesSuite) TestAnAppsPolicyIsNotAnotherAppsPolicy() {
	s.put(map[string]any{"prompt_injection": true})

	stranger := s.data.backendOfAnotherApp()
	var read Policy
	s.Require().Equal(http.StatusOK, stranger.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.PromptInjection, "the other app has a policy of its own, and it is empty")
}

func (s *PoliciesSuite) TestAllowedModelsAndTagsAreStoredAndReadBack() {
	s.put(map[string]any{
		"allowed_models": []string{"vision/vision-model"},
		"tags":           map[string]string{"application": "athena"},
	})

	var read Policy
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Require().NotNil(read.AllowedModels)
	s.Equal([]string{"vision/vision-model"}, *read.AllowedModels)
	s.Equal(map[string]string{"application": "athena"}, read.Tags)
}

func (s *PoliciesSuite) TestAnEmptyAllowlistReadsBackAsAllowingNothing() {
	stored := s.put(map[string]any{"allowed_models": []string{}})

	s.Require().NotNil(stored.AllowedModels, "an empty list is not the same as no list")
	s.Empty(*stored.AllowedModels)
}

func (s *PoliciesSuite) TestAnAllowlistNamingAModelNothingRoutesIsRefused() {
	status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/app",
		map[string]any{"allowed_models": []string{"nobody/no-model"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "nobody/no-model")
}

func (s *PoliciesSuite) TestTagsTheRollupsCannotCarryAreRefused() {
	status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/app",
		map[string]any{"tags": map[string]string{"not a key": "value"}})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "not a key")
}

func (s *PoliciesSuite) TestARequestForAModelThePolicyDoesNotAllowIsRefused() {
	s.put(map[string]any{"allowed_models": []string{"vision/vision-model"}})

	status, failure := s.serverClient.failure(http.MethodPost, "/v1/search", SearchRequest{Query: "what is the time"})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "do not allow the model")
}

func (s *PoliciesSuite) TestUsageIsRecordedUnderThePolicysTagsOverTheRequests() {
	s.put(map[string]any{"tags": map[string]string{"application": "athena"}})
	sent := map[string]string{"application": "spoofed", "feature": s.utils.uuid()}

	status, payload := s.serverClient.call(http.MethodPost, "/v1/search",
		SearchRequest{Query: "what is the time", Tags: &sent})
	s.Require().Equal(http.StatusOK, status, string(payload))

	want := map[string]string{"application": "athena", "feature": sent["feature"]}
	s.Require().Eventually(func() bool {
		var rows []store.Request
		err := s.store.ShardDB().NewSelect().Model(&rows).Where("customer_id = ?", s.customerID()).Scan(context.Background())
		return err == nil && len(rows) == 1 && maps.Equal(rows[0].Tags, want)
	}, 5*time.Second, 50*time.Millisecond)
}

func (s *PoliciesSuite) TestAnAppsDailyLimitIsStoredAndReadBack() {
	stored := s.put(map[string]any{"quota": map[string]any{
		"messages_per_user_per_day": 20_000, "tokens_per_user_per_day": 0,
	}})
	s.Require().NotNil(stored.Quota)

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Require().NotNil(read.Quota)
	s.Equal(pointerTo(int64(20_000)), read.Quota.MessagesPerUserPerDay)
	s.Equal(pointerTo(int64(0)), read.Quota.TokensPerUserPerDay, "zero is no cap, kept apart from left out")
}

func (s *PoliciesSuite) TestAPolicyThatLeavesTheDailyLimitOutClearsIt() {
	// A PUT replaces the whole policy, the daily limit as much as the rest.
	s.put(map[string]any{"quota": map[string]any{"messages_per_user_per_day": 3}})

	written := s.put(map[string]any{"prompt_injection": true})
	s.Nil(written.Quota)

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.Quota)
}

func (s *PoliciesSuite) TestADailyLimitOutsideItsBoundsIsRefused() {
	for field, over := range map[string]int64{
		"messages_per_user_per_day": 10_000_001,
		"tokens_per_user_per_day":   1_000_000_000_001,
	} {
		for _, sent := range []int64{-1, over} {
			status, body := s.serverClient.call(http.MethodPut, "/v1/policies/app",
				map[string]any{"quota": map[string]any{field: sent}})

			s.Equal(http.StatusBadRequest, status, field, sent)
			s.Contains(string(body), `"code":"validation_failed"`, field, sent)
			s.Contains(string(body), field, sent)
		}
	}
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.Quota)
}

func (s *PoliciesSuite) TestAQuotaSettingNeitherNumberIsStoredAsNoQuota() {
	stored := s.put(map[string]any{"quota": map[string]any{}})
	s.Nil(stored.Quota)

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.Quota, "a quota with no number is no opinion")
}

// TestAPolicyTheDatabaseCannotSaveIsAnsweredAsInternal (AI-3575): a write the database fails
// is not the caller's to correct, so it is a 500 that quotes none of the query.
func (s *PoliciesSuite) TestAPolicyTheDatabaseCannotSaveIsAnsweredAsInternal() {
	s.failQueries(`INSERT INTO "policies"`)

	for _, path := range []string{"/v1/policies/app", "/v1/policies/organization"} {
		status, body := s.serverClient.call(http.MethodPut, path, map[string]any{"prompt_injection": true})

		s.Equal(http.StatusInternalServerError, status, path)
		s.Contains(string(body), `"code":"internal_error"`, path)
		s.NotContains(string(body), "policies", path)
		s.NotContains(string(body), "deadline", path)
	}
}

// TestAPolicyTheDatabaseCannotReadIsAnsweredAsInternal (AI-3575): the read as much as the write.
func (s *PoliciesSuite) TestAPolicyTheDatabaseCannotReadIsAnsweredAsInternal() {
	s.failQueries(`FROM "policies"`)

	for _, path := range []string{"/v1/policies/app", "/v1/policies/organization"} {
		status, body := s.serverClient.call(http.MethodGet, path, nil)

		s.Equal(http.StatusInternalServerError, status, path)
		s.Contains(string(body), `"code":"internal_error"`, path)
		s.NotContains(string(body), "policies", path)
		s.NotContains(string(body), "deadline", path)
	}
}

// put stores the policy the body describes.
func (s *PoliciesSuite) put(body map[string]any) Policy {
	var stored Policy
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodPut, "/v1/policies/app", body, &stored))
	return stored
}

func (s *PoliciesSuite) TestTheOrganizationRequirementIsNotWritableOverHTTP() {
	// Any app's backend can write its organization's policy, and this setting would let one
	// app keep all its siblings out of the shared app. It is the operator's.
	status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/organization",
		map[string]any{"require_own_stream_app": true})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "operator")

	required := true
	s.Require().NoError(s.store.Policies.Upsert(context.Background(), &store.Policy{Scope: store.ScopeOrganization,
		ScopeID: s.app.organization.ID, Document: store.PolicyDocument{RequireOwnStreamApp: &required}}))
	var written Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/organization",
		map[string]any{"prompt_injection": true}, &written))
	s.Require().NotNil(written.RequireOwnStreamApp, "a write over HTTP keeps what the operator set")
	s.True(*written.RequireOwnStreamApp)
}

func (s *PoliciesSuite) TestAnOrganizationPolicyReadAndWrittenBackKeepsTheOperatorsRequirement() {
	required := true
	s.Require().NoError(s.store.Policies.Upsert(context.Background(), &store.Policy{Scope: store.ScopeOrganization,
		ScopeID: s.app.organization.ID, Document: store.PolicyDocument{RequireOwnStreamApp: &required}}))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/organization",
		map[string]any{"tags": map[string]string{"team": "a"}}, nil))

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/organization", nil, &read))
	read.Tags["team"] = "b"
	status := s.serverClient.do(http.MethodPut, "/v1/policies/organization", read, nil)

	s.Require().Equal(http.StatusOK, status, "a backend writes back what it read with only its tags changed")
	// A replica's cached policy is dropped when Redis says so, a moment after the write.
	var written Policy
	s.Require().Eventually(func() bool {
		written = Policy{}
		return s.serverClient.do(http.MethodGet, "/v1/policies/organization", nil, &written) == http.StatusOK &&
			written.Tags["team"] == "b"
	}, settleFor, 10*time.Millisecond)
	s.Require().NotNil(written.RequireOwnStreamApp)
	s.True(*written.RequireOwnStreamApp)
}

func (s *PoliciesSuite) TestChangingTheOrganizationRequirementOverHTTPIsRefused() {
	required := true
	s.Require().NoError(s.store.Policies.Upsert(context.Background(), &store.Policy{Scope: store.ScopeOrganization,
		ScopeID: s.app.organization.ID, Document: store.PolicyDocument{RequireOwnStreamApp: &required}}))

	status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/organization",
		map[string]any{"require_own_stream_app": false})

	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "operator")
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/organization", nil, &read))
	s.Require().NotNil(read.RequireOwnStreamApp)
	s.True(*read.RequireOwnStreamApp)
}

func (s *PoliciesSuite) TestAnAppMayRequireItsOwnStreamApp() {
	stored := s.put(map[string]any{"require_own_stream_app": true})

	s.Require().NotNil(stored.RequireOwnStreamApp)
	s.True(*stored.RequireOwnStreamApp)
}

func (s *PoliciesSuite) TestAToolOutputRetentionIsStoredAndReadBack() {
	stored := s.put(map[string]any{"tool_output_retention": "30d"})
	s.Equal("30d", value(stored.ToolOutputRetention))

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Equal("30d", value(read.ToolOutputRetention))

	cleared := s.put(map[string]any{})
	s.Nil(cleared.ToolOutputRetention, "a policy left out keeps tool output as long as the session again")
}

func (s *PoliciesSuite) TestAToolOutputRetentionOutsideItsBoundsIsRefused() {
	for _, retention := range []string{"3651d", "87601h"} {
		status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/app",
			map[string]any{"tool_output_retention": retention})
		s.Equal(http.StatusBadRequest, status, retention)
		s.Contains(failure, "tool_output_retention", retention)
	}
	for _, retention := range []string{"0d", "30m", "forever", "1w"} {
		status, body := s.serverClient.call(http.MethodPut, "/v1/policies/app",
			map[string]any{"tool_output_retention": retention})
		s.Equal(http.StatusBadRequest, status, retention)
		s.Contains(string(body), `"code":"validation_failed"`, retention)
	}
}

func (s *PoliciesSuite) TestAConversationRetentionIsStoredReadBackAndCleared() {
	stored := s.put(map[string]any{"conversation_retention": "30d"})
	s.Equal("30d", value(stored.ConversationRetention))

	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Equal("30d", value(read.ConversationRetention))

	disabled := s.put(map[string]any{"conversation_retention": "none"})
	s.Equal("none", value(disabled.ConversationRetention))

	cleared := s.put(map[string]any{})
	s.Nil(cleared.ConversationRetention, "a policy left out falls back to the organization or 90d default")
}

func (s *PoliciesSuite) TestAConversationRetentionOutsideBoundsIsRefused() {
	// Below 24h, above 1825d on an app policy, and above 3650d everywhere are refused.
	for _, retention := range []string{"1h", "23h", "1826d", "3650d", "3651d"} {
		status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/app",
			map[string]any{"conversation_retention": retention})
		s.Equal(http.StatusBadRequest, status, retention)
		s.Contains(failure, "conversation_retention", retention)
	}
	for _, retention := range []string{"0d", "30m", "forever", "1w", "213505d"} {
		status, body := s.serverClient.call(http.MethodPut, "/v1/policies/app",
			map[string]any{"conversation_retention": retention})
		s.Equal(http.StatusBadRequest, status, retention)
		s.Contains(string(body), `"code":"validation_failed"`, retention)
	}
	// Minimum (24h) and standard maximum (1825d) succeed on an app policy.
	s.Equal("24h", value(s.put(map[string]any{"conversation_retention": "24h"}).ConversationRetention))
	s.Equal("1825d", value(s.put(map[string]any{"conversation_retention": "1825d"}).ConversationRetention))
}

func (s *PoliciesSuite) TestEnterpriseOrganizationMaySetConversationRetentionUpToTenYears() {
	// Non-enterprise organization is capped at 1825d.
	status, failure := s.serverClient.failure(http.MethodPut, "/v1/policies/organization",
		map[string]any{"conversation_retention": "3650d"})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "enterprise")

	// Upgrade organization to enterprise tier: up to 3650d is allowed on the organization policy.
	_, err := s.store.Organizations.SetTier(context.Background(), s.app.organization.ID, "enterprise")
	s.Require().NoError(err)

	var stored Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodPut, "/v1/policies/organization",
		map[string]any{"conversation_retention": "3650d"}, &stored))
	s.Equal("3650d", value(stored.ConversationRetention))

	// Even on an enterprise organization, > 3650d is refused and an app policy stays capped at 1825d.
	status, _ = s.serverClient.failure(http.MethodPut, "/v1/policies/organization",
		map[string]any{"conversation_retention": "3651d"})
	s.Equal(http.StatusBadRequest, status)
	status, _ = s.serverClient.failure(http.MethodPut, "/v1/policies/app",
		map[string]any{"conversation_retention": "3650d"})
	s.Equal(http.StatusBadRequest, status)
}

func (s *PoliciesSuite) TestAConversationRetentionIsRefusedInAUserPolicy() {
	status, failure := s.staff().failure(http.MethodPut,
		s.customerPolicyPath(s.app.organization.ID, "user", store.UserScopeID(s.customerID(), "ann")),
		map[string]any{"conversation_retention": "30d"})
	s.Equal(http.StatusBadRequest, status)
	s.Contains(failure, "quota")
}

func (s *PoliciesSuite) TestAllowedReturnURLsAreStoredAndReadBack() {
	entries := []string{"https://app.example/connected/*", "com.example.app:/connected", "http://127.0.0.1/callback"}

	stored := s.put(map[string]any{"allowed_return_urls": entries})

	s.Equal(entries, stored.AllowedReturnURLs)
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Equal(entries, read.AllowedReturnURLs)
}

func (s *PoliciesSuite) TestAnAllowedReturnURLThatCannotBeAnEntryIsRefusedAtItsIndex() {
	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/policies/app", map[string]any{"allowed_return_urls": []string{
		"https://app.example/connected?from=app", listedReturnURL, "com.example.app:",
	}})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{
		Message: "validation failed: must not have a query (body.allowed_return_urls[0]); must have a host or a path " +
			"after the scheme, such as com.example.app:/connected (body.allowed_return_urls[2])",
		Type: ErrorTypeInvalidRequest, Code: "validation_failed",
		DocURL: "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{
			"allowed_return_urls.0": "must not have a query",
			"allowed_return_urls.2": "must have a host or a path after the scheme, such as com.example.app:/connected",
		},
	}, refused)
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.AllowedReturnURLs, "nothing of a refused policy is written")
}

func (s *PoliciesSuite) TestRepeatedAllowedReturnURLsAreRefused() {
	s.assertEntriesRefused([]string{"https://app.example/a", "https://app.example/a"}, "expected array items to be unique")
}

func (s *PoliciesSuite) TestMoreThan32AllowedReturnURLsAreRefused() {
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("https://app.example/%d", i)
	}

	s.assertEntriesRefused(many, "expected array length <= 32")

	s.Len(s.put(map[string]any{"allowed_return_urls": many[:32]}).AllowedReturnURLs, 32)
}

// assertEntriesRefused checks that saving entries as the app's allowed_return_urls answers a 400
// with problem on the list.
func (s *PoliciesSuite) assertEntriesRefused(entries []string, problem string) {
	s.T().Helper()
	status, refused := s.serverClient.failureDetail(http.MethodPut, "/v1/policies/app",
		map[string]any{"allowed_return_urls": entries})

	s.Equal(http.StatusBadRequest, status)
	s.Equal(ErrorDetail{
		Message: "validation failed: " + problem + " (body.allowed_return_urls)",
		Type:    ErrorTypeInvalidRequest, Code: "validation_failed",
		DocURL:          "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{"allowed_return_urls": problem},
	}, refused)
}

// assertAllowedReturnURLsRefused checks that client puts allowed_return_urls, a list and an empty
// one, at path and gets the 400 that names policy.
func (s *PoliciesSuite) assertAllowedReturnURLsRefused(client *testClient, path, policy string) {
	s.T().Helper()
	for _, entries := range [][]string{{listedReturnURL}, {}} {
		status, refused := client.failureDetail(http.MethodPut, path, map[string]any{"allowed_return_urls": entries})

		s.Equal(http.StatusBadRequest, status, path)
		s.Equal(ErrorDetail{
			Message: "validation failed: must be set in the app policy, not in " + policy + " (body.allowed_return_urls)",
			Type:    ErrorTypeInvalidRequest, Code: "validation_failed",
			DocURL:          "https://getstream.io/agents/docs/api/errors/#validation_failed",
			ExceptionFields: map[string]string{"allowed_return_urls": "must be set in the app policy, not in " + policy},
		}, refused, path)
	}
}

func (s *PoliciesSuite) TestAllowedReturnURLsAreRefusedInTheOrganizationPolicyOfTheApp() {
	s.assertAllowedReturnURLsRefused(s.serverClient, "/v1/policies/organization", "the organization policy")

	var organization Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/organization", nil, &organization))
	s.Nil(organization.AllowedReturnURLs)
}

func (s *PoliciesSuite) TestAllowedReturnURLsAreRefusedInTheOrganizationPolicyOfACustomer() {
	s.assertAllowedReturnURLsRefused(s.staff(),
		s.customerPolicyPath(s.app.organization.ID, "organization", s.app.organization.ID), "the organization policy")
}

func (s *PoliciesSuite) TestAllowedReturnURLsAreRefusedInAUserPolicy() {
	s.assertAllowedReturnURLsRefused(s.staff(),
		s.customerPolicyPath(s.app.organization.ID, "user", store.UserScopeID(s.customerID(), "ann")), "a user policy")
}

func (s *PoliciesSuite) TestConsentConfirmationIsOffUntilTheAppPolicySetsIt() {
	var read Policy
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Nil(read.RequireConsentConfirmation, "a policy that never set it does not have it")

	s.Equal(pointerTo(true), s.put(map[string]any{"require_consent_confirmation": true}).RequireConsentConfirmation)

	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/v1/policies/app", nil, &read))
	s.Equal(pointerTo(true), read.RequireConsentConfirmation)
}

// The organization policy refuses require_consent_confirmation, and with allowed_return_urls each field gets its
// own refusal.
func (s *PoliciesSuite) TestConsentConfirmationIsRefusedInTheOrganizationPolicy() {
	s.assertConsentConfirmationRefused(s.serverClient, "/v1/policies/organization", "the organization policy")
}

// A user policy refuses require_consent_confirmation, and with allowed_return_urls each field gets its own refusal.
func (s *PoliciesSuite) TestConsentConfirmationIsRefusedInAUserPolicy() {
	s.assertConsentConfirmationRefused(s.staff(),
		s.customerPolicyPath(s.app.organization.ID, "user", store.UserScopeID(s.customerID(), "ann")), "a user policy")
}

// assertConsentConfirmationRefused checks that client's PUT of require_consent_confirmation and allowed_return_urls to
// the policy at path is refused, with one refusal for each field.
func (s *PoliciesSuite) assertConsentConfirmationRefused(client *testClient, path, policy string) {
	s.T().Helper()
	refusal := "must be set in the app policy, not in " + policy
	status, refused := client.failureDetail(http.MethodPut, path,
		map[string]any{"require_consent_confirmation": false, "allowed_return_urls": []string{listedReturnURL}})

	s.Equal(http.StatusBadRequest, status, path)
	s.Equal(ErrorDetail{
		Message: "validation failed: " + refusal + " (body.allowed_return_urls); " + refusal + " (body.require_consent_confirmation)",
		Type:    ErrorTypeInvalidRequest, Code: "validation_failed",
		DocURL:          "https://getstream.io/agents/docs/api/errors/#validation_failed",
		ExceptionFields: map[string]string{"allowed_return_urls": refusal, "require_consent_confirmation": refusal},
	}, refused, path)
}
