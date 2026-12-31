package keypool

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ResolveSuite struct {
	suite.Suite
}

func TestResolveSuite(t *testing.T) {
	suite.Run(t, new(ResolveSuite))
}

func (s *ResolveSuite) TestLegacyOnlyResolvesWhenPrimaryIsAbsentAndAliasAllowed() {
	s.T().Setenv("TEST_LEGACY_OPENAI_KEY", "legacy-1,legacy-2")
	s.T().Setenv("TEST_LEGACY_OPENAI_KEY_1", "legacy-3")

	res, err := ResolveAccountPool("TEST_PRIMARY_OPENAI_KEY_ABSENT", "TEST_LEGACY_OPENAI_KEY", true)

	s.Require().NoError(err)
	s.Equal([]string{"legacy-1", "legacy-2", "legacy-3"}, res.Keys)
	s.Equal("legacy-1,legacy-2,legacy-3", res.Raw)
	s.Equal("TEST_LEGACY_OPENAI_KEY", res.SourceEnv)
	s.True(res.UsedLegacyAlias)
	s.False(res.PrimaryPresent)
}

func (s *ResolveSuite) TestPrimaryWinsExclusivelyAndNeverMergesLegacyKeys() {
	s.T().Setenv("TEST_PRIMARY_BOTH_KEY", "primary-1")
	s.T().Setenv("TEST_PRIMARY_BOTH_KEY_1", "primary-2")
	s.T().Setenv("TEST_LEGACY_BOTH_KEY", "legacy-1")

	res, err := ResolveAccountPool("TEST_PRIMARY_BOTH_KEY", "TEST_LEGACY_BOTH_KEY", true)

	s.Require().NoError(err)
	s.Equal([]string{"primary-1", "primary-2"}, res.Keys)
	s.Equal("TEST_PRIMARY_BOTH_KEY", res.SourceEnv)
	s.False(res.UsedLegacyAlias)
	s.True(res.PrimaryPresent)
}

func (s *ResolveSuite) TestNumberedPrimaryAloneResolvesWithoutBaseVar() {
	s.T().Setenv("TEST_NUMBERED_KEY_2", "k-two")
	s.T().Setenv("TEST_NUMBERED_KEY_1", "k-one")
	s.T().Setenv("TEST_LEGACY_NUM_KEY", "legacy-ignored")

	res, err := ResolveAccountPool("TEST_NUMBERED_KEY", "TEST_LEGACY_NUM_KEY", true)

	s.Require().NoError(err)
	s.Equal([]string{"k-one", "k-two"}, res.Keys)
	s.Equal("TEST_NUMBERED_KEY", res.SourceEnv)
	s.False(res.UsedLegacyAlias)
	s.True(res.PrimaryPresent)
}

func (s *ResolveSuite) TestEmptyOrMalformedPrimaryDoesNotFallBackToLegacy() {
	s.T().Setenv("TEST_EMPTY_PRIMARY_KEY", " , , ")
	s.T().Setenv("TEST_LEGACY_FOR_EMPTY_KEY", "legacy-must-not-be-used")

	res, err := ResolveAccountPool("TEST_EMPTY_PRIMARY_KEY", "TEST_LEGACY_FOR_EMPTY_KEY", true)

	s.Require().ErrorIs(err, ErrEmptyPrimaryPool)
	s.Empty(res.Keys)
	s.Empty(res.Raw)
	s.True(res.PrimaryPresent)
	s.False(res.UsedLegacyAlias)
}

func (s *ResolveSuite) TestDisallowedLegacyAliasReturnsEmptyWhenPrimaryAbsent() {
	s.T().Setenv("TEST_LEGACY_BLOCKED_KEY", "legacy-general-key")

	res, err := ResolveAccountPool("TEST_HIPAA_PRIMARY_KEY_ABSENT", "TEST_LEGACY_BLOCKED_KEY", false)

	s.Require().NoError(err)
	s.Empty(res.Keys)
	s.Empty(res.SourceEnv)
	s.False(res.UsedLegacyAlias)
	s.False(res.PrimaryPresent)
}

func (s *ResolveSuite) TestPrimaryPoolRegistersItsSourceNameForSharedPools() {
	s.T().Setenv("TEST_SHARED_PRIMARY_POOL", "shared-primary-a,shared-primary-b")

	res, err := ResolveAccountPool("TEST_SHARED_PRIMARY_POOL", "", false)
	s.Require().NoError(err)

	pool := FromEnv(res.Raw, "FALLBACK_VAR_NAME")
	s.Equal("TEST_SHARED_PRIMARY_POOL", pool.source,
		"metrics and ownership should attribute the pool to the primary env var it came from")
}
