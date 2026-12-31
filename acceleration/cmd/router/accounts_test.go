package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
)

type AccountsCLISuite struct {
	suite.Suite
}

func TestAccountsCLISuite(t *testing.T) {
	suite.Run(t, new(AccountsCLISuite))
}

func (s *AccountsCLISuite) TestAccountsCheckReportsRedactedReadinessAndNeverPrintsSecrets() {
	s.T().Setenv("CLI_TEST_GEN_KEY", "sk-never-leak-this-secret-token")

	dir := s.T().TempDir()
	accountsPath := filepath.Join(dir, "accounts.yaml")
	routingPath := filepath.Join(dir, "router.yaml")

	s.Require().NoError(os.WriteFile(accountsPath, []byte(`
revision: cli-test-v1
accounts:
  openai_general_us:
    provider: openai
    service: openai
    auth:
      type: api_key
      api_key_env: CLI_TEST_GEN_KEY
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
`), 0o600))

	s.Require().NoError(os.WriteFile(routingPath, []byte(`
llm:
  providers:
    - provider: openai
      model: gpt-6.3-astra
      profiles: openai_llm
      languages: ["*"]
`), 0o600))

	var buf bytes.Buffer
	err := runAccounts([]string{"check", "--file", accountsPath, "--routing", routingPath}, config.Config{}, &buf)
	s.Require().NoError(err)
	out := buf.String()
	s.Contains(out, "cli-test-v1")
	s.Contains(out, "openai_general_us")
	s.Contains(out, "CLI_TEST_GEN_KEY")
	s.NotContains(out, "sk-never-leak-this-secret-token")

	// Unsetting the key causes accounts check to fail non-zero.
	s.T().Setenv("CLI_TEST_GEN_KEY", "")
	buf.Reset()
	err = runAccounts([]string{"check", "--file", accountsPath, "--routing", routingPath}, config.Config{}, &buf)
	s.Require().Error(err)
	s.ErrorContains(err, "failed with 1 issue")
}

func (s *AccountsCLISuite) TestAccountsCheckDetectsNegativeMarginWithoutPriceAttributesAndPassesWithThem() {
	s.T().Setenv("CLI_TEST_HIPAA_KEY", "sk-hipaa-secret")

	dir := s.T().TempDir()
	routingPath := filepath.Join(dir, "router.yaml")
	costCardsPath := filepath.Join(dir, "cost-cards.yaml")
	badAccountsPath := filepath.Join(dir, "accounts-bad.yaml")
	goodAccountsPath := filepath.Join(dir, "accounts-good.yaml")

	s.Require().NoError(os.WriteFile(routingPath, []byte(`
llm:
  providers:
    - provider: openai
      model: gpt-6.3-astra
      profiles: openai_llm
      languages: ["*"]
`), 0o600))

	s.Require().NoError(os.WriteFile(costCardsPath, []byte(`
version: test-cc-v1
entries:
  - cost_card: openai_us_hipaa
    modality: llm
    provider: openai
    model: gpt-6.3-astra
    region: us
    rates:
      input_tokens: {usd: 8.8, per: 1000000}
      output_tokens: {usd: 44.0, per: 1000000}
`), 0o600))

	// Without price_attributes: {data_residency: us}, the +10% HIPAA vendor cost ($8.80)
	// exceeds the standard US sell price ($8.64), so accounts check fails!
	s.Require().NoError(os.WriteFile(badAccountsPath, []byte(`
revision: bad-margin-v1
accounts:
  openai_hipaa_us:
    provider: openai
    service: openai
    cost_card: openai_us_hipaa
    auth:
      type: api_key
      api_key_env: CLI_TEST_HIPAA_KEY
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        routes:
          - account: openai_hipaa_us
            endpoint: https://us.api.openai.com/v1
`), 0o600))

	var buf bytes.Buffer
	err := runAccounts([]string{"check", "--file", badAccountsPath, "--routing", routingPath, "--cost-cards", costCardsPath}, config.Config{}, &buf)
	s.Require().Error(err)
	s.Contains(buf.String(), "negative margin")

	// Adding price_attributes: {data_residency: us} selects the +10% sell SKU ($9.504/1M) -> passes!
	s.Require().NoError(os.WriteFile(goodAccountsPath, []byte(`
revision: good-margin-v1
accounts:
  openai_hipaa_us:
    provider: openai
    service: openai
    cost_card: openai_us_hipaa
    auth:
      type: api_key
      api_key_env: CLI_TEST_HIPAA_KEY
    allowed_uses: [approved_hipaa]
    handling:
      hipaa: true
      trains_on_data: no
      retention: none
profiles:
  openai_llm:
    operation: llm.generate
    regions:
      us:
        routes:
          - account: openai_hipaa_us
            endpoint: https://us.api.openai.com/v1
            price_attributes:
              data_residency: us
`), 0o600))

	buf.Reset()
	err = runAccounts([]string{"check", "--file", goodAccountsPath, "--routing", routingPath, "--cost-cards", costCardsPath}, config.Config{}, &buf)
	s.Require().NoError(err, buf.String())
}
