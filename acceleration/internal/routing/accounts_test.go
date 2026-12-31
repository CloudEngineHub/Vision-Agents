package routing

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
)

type ProviderAccountsSuite struct {
	suite.Suite
}

func TestProviderAccountsSuite(t *testing.T) {
	suite.Run(t, new(ProviderAccountsSuite))
}

func (s *ProviderAccountsSuite) writeTempFile(name, content string) string {
	s.T().Helper()
	path := filepath.Join(s.T().TempDir(), name)
	s.Require().NoError(os.WriteFile(path, []byte(content), 0o600))
	return path
}

func (s *ProviderAccountsSuite) TestLoadProviderAccountsRefusesBothFileAndInlineYAML() {
	path := s.writeTempFile("accounts.yaml", "accounts: {}\nprofiles: {}\n")
	_, err := LoadProviderAccounts(path, "accounts: {}\nprofiles: {}\n")
	s.Require().Error(err)
	s.ErrorContains(err, "cannot set both file and inline YAML")
}

func (s *ProviderAccountsSuite) TestLoadProviderAccountsEmptyReturnsNil() {
	accounts, err := LoadProviderAccounts("", "")
	s.Require().NoError(err)
	s.Nil(accounts)
}

func (s *ProviderAccountsSuite) TestLoadProviderAccountsRejectsLegacyAliasOnHIPAAAccount() {
	raw := `
accounts:
  openai_hipaa_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_HIPAA_US
      legacy_api_key_env: OPENAI_API_KEY
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
profiles: {}
`
	_, err := LoadProviderAccounts("", raw)
	s.Require().Error(err)
	s.ErrorContains(err, "legacy_api_key_env")
}

func (s *ProviderAccountsSuite) TestLoadProviderAccountsRejectsModeElevatingAccountUse() {
	raw := `
accounts:
  openai_general_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_GENERAL_US
    allowed_uses: [general]
    handling:
      hipaa: false
      trains_on_data: no
      retention: 30d
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        accounts: [openai_general_us]
    modes:
      - name: hipaa_zdr
        allowed_uses: [approved_hipaa]
        handling:
          hipaa: true
          trains_on_data: no
          retention: none
`
	_, err := LoadProviderAccounts("", raw)
	s.Require().Error(err)
	s.ErrorContains(err, "cannot grant hipaa on a non-HIPAA account")
}

func (s *ProviderAccountsSuite) TestProfileExpansionProducesDistinctBindingsForSameModelAndRegion() {
	accountsYAML := `
accounts:
  openai_general_us:
    provider: openai
    service: openai
    quota_group: openai_general_us
    invoice_account_ref: inv_openai_general_us
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_GENERAL_US
      legacy_api_key_env: OPENAI_API_KEY
    allowed_uses: [general]
    handling:
      hipaa: false
      trains_on_data: no
      retention: 30d
    cost_card: openai_us_general
  openai_hipaa_us:
    provider: openai
    service: openai
    quota_group: openai_hipaa_us
    invoice_account_ref: inv_openai_hipaa_us
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_HIPAA_US
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
    cost_card: openai_us_hipaa
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        endpoint: https://api.openai.com/v1
        processing: us
        storage: us
        routes:
          - account: openai_general_us
          - account: openai_hipaa_us
            controls:
              store: false
              background: false
`
	routingYAML := `
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
      priority: 1
`
	accounts, err := LoadProviderAccounts("", accountsYAML)
	s.Require().NoError(err)
	s.Require().NotEmpty(accounts.Revision)

	cfgPath := s.writeTempFile("routing.yaml", routingYAML)
	cfg, _, err := LoadConfigWithAccounts(cfgPath, accounts)
	s.Require().NoError(err)

	providers := cfg[LLM].Providers
	s.Require().Len(providers, 2)

	general := providers[0]
	hipaa := providers[1]

	s.True(general.Binding.Explicit)
	s.True(hipaa.Binding.Explicit)
	s.NotEqual(general.Binding.ID, hipaa.Binding.ID)
	s.Contains(general.Binding.ID, "bnd_")
	s.Contains(hipaa.Binding.ID, "bnd_")
	s.Equal("openai_general_us", general.Binding.AccountID)
	s.Equal("openai_hipaa_us", hipaa.Binding.AccountID)
	s.False(general.BAA)
	s.True(hipaa.BAA)
	s.Equal("inv_openai_hipaa_us", hipaa.Binding.InvoiceAccountRef)
	s.Equal("openai_us_hipaa", hipaa.Binding.CostCard)
	s.NotNil(hipaa.Binding.Controls.Store)
	s.False(*hipaa.Binding.Controls.Store)

	// Customer sell items stay deduplicated to one logical (modality, provider, model, region).
	items := Items(cfg)
	s.Require().Len(items, 1)
	s.Equal(pricing.Item{
		Modality: string(LLM),
		Provider: "openai",
		Model:    "gpt-5-mini",
		Region:   "us",
	}, items[0])
}

func (s *ProviderAccountsSuite) TestProfileModelRefusesMixingProfilesWithLegacyConnectionFields() {
	accountsYAML := `
accounts:
  openai_general_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_GENERAL_US
    allowed_uses: [general]
    handling:
      trains_on_data: no
      retention: 30d
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        accounts: [openai_general_us]
`
	routingYAML := `
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
      api_key_env: OPENAI_API_KEY
`
	accounts, err := LoadProviderAccounts("", accountsYAML)
	s.Require().NoError(err)

	cfgPath := s.writeTempFile("routing.yaml", routingYAML)
	_, _, err = LoadConfigWithAccounts(cfgPath, accounts)
	s.Require().Error(err)
	s.ErrorContains(err, "cannot mix profiles")
}

func (s *ProviderAccountsSuite) TestExplicitBindingNeverInheritsVendorWideHipaaProvidersFlag() {
	accountsYAML := `
accounts:
  openai_general_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: OPENAI_API_KEY_GENERAL_US
    allowed_uses: [general]
    handling:
      hipaa: false
      trains_on_data: no
      retention: 30d
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        accounts: [openai_general_us]
`
	routingYAML := `
hipaa_providers:
  - openai
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
`
	accounts, err := LoadProviderAccounts("", accountsYAML)
	s.Require().NoError(err)

	cfgPath := s.writeTempFile("routing.yaml", routingYAML)
	cfg, _, err := LoadConfigWithAccounts(cfgPath, accounts)
	s.Require().NoError(err)
	s.Require().Len(cfg[LLM].Providers, 1)
	s.False(cfg[LLM].Providers[0].BAA)
}

func (s *ProviderAccountsSuite) TestLegacyConfigWithoutAccountsRemainsUnchanged() {
	legacy, err := LoadConfig("")
	s.Require().NoError(err)

	withNil, _, err := LoadConfigWithAccounts("", nil)
	s.Require().NoError(err)

	s.Equal(len(legacy), len(withNil))
	for mod, legacyMod := range legacy {
		s.Equal(len(legacyMod.Providers), len(withNil[mod].Providers))
		for i := range legacyMod.Providers {
			s.Equal(legacyMod.Providers[i].Provider, withNil[mod].Providers[i].Provider)
			s.Equal(legacyMod.Providers[i].Model, withNil[mod].Providers[i].Model)
			s.Equal(legacyMod.Providers[i].Region, withNil[mod].Providers[i].Region)
			s.Equal(legacyMod.Providers[i].BAA, withNil[mod].Providers[i].BAA)
			s.False(withNil[mod].Providers[i].Binding.Explicit)
		}
	}
}

func (s *ProviderAccountsSuite) TestCheckAccountsReportsStatusWithoutExposingSecretValues() {
	s.T().Setenv("TEST_ACC_GEN_KEY", "sk-super-secret-general-value")
	s.T().Setenv("TEST_ACC_HIPAA_KEY", "")

	accountsYAML := `
accounts:
  gen_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: TEST_ACC_GEN_KEY
    allowed_uses: [general]
    handling:
      trains_on_data: no
      retention: 30d
  hipaa_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: TEST_ACC_HIPAA_KEY
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
    evidence_ref: baa-2025
    evidence_expires_at: 2025-01-01T00:00:00Z
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        accounts: [gen_us, hipaa_us]
`
	accounts, err := LoadProviderAccounts("", accountsYAML)
	s.Require().NoError(err)

	cfgPath := s.writeTempFile("routing.yaml", `
llm:
  providers:
    - provider: openai
      model: gpt-5-mini
      profiles: openai_llm
      languages: ["*"]
`)
	cfg, _, err := LoadConfigWithAccounts(cfgPath, accounts)
	s.Require().NoError(err)

	report := CheckAccounts(cfg, accounts, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	s.Equal(accounts.Revision, report.Revision)
	s.False(report.OK())
	s.Require().Len(report.Accounts, 2)

	byID := map[string]AccountCheckStatus{}
	for _, status := range report.Accounts {
		byID[status.AccountID] = status
		s.NotContains(status.Issue, "sk-super-secret-general-value")
		s.NotContains(status.SourceEnv, "sk-super-secret-general-value")
	}

	s.True(byID["gen_us"].Ready)
	s.Equal(1, byID["gen_us"].KeyCount)
	s.False(byID["gen_us"].UsedLegacyAlias)

	s.False(byID["hipaa_us"].Ready)
	s.True(byID["hipaa_us"].EvidenceExpired)
}
