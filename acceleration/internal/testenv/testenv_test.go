package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/campaign"
)

type DatabaseSuite struct {
	suite.Suite
}

func TestDatabaseSuite(t *testing.T) {
	suite.Run(t, new(DatabaseSuite))
}

// dsnFor names a database on a port nothing listens on, so a name that passes is not created.
func dsnFor(name string) string {
	return "postgres://postgres:postgres@127.0.0.1:1/" + name + "?sslmode=disable"
}

func (s *DatabaseSuite) TestASuiteDatabaseIsNamedAfterTheSuite() {
	s.Equal(dsnFor("model_router_scheduler_test"), Database(dsnFor("model_router_test"), "scheduler"))
}

func (s *DatabaseSuite) TestANameOfAtMost63BytesIsKept() {
	// Database turns "_test" into "_x_test", two bytes longer: 61 become 63.
	base := strings.Repeat("a", 61-len("_test")) + "_test"

	s.NotPanics(func() { Database(dsnFor(base), "x") })
}

func (s *DatabaseSuite) TestANameOver63BytesIsRefusedBeforePostgresCutsIt() {
	prefix := strings.Repeat("a", 62-len("_test"))

	s.PanicsWithValue(
		`testenv: database name "`+prefix+`_x_test" is 64 bytes and Postgres keeps 63: shorten the suite's name`,
		func() { Database(dsnFor(prefix+"_test"), "x") })
}

func (s *DatabaseSuite) TestTheLimitIsInBytesNotCharacters() {
	// 29 two-byte letters and "_test" are 34 characters and 63 bytes; Database adds one more.
	name := strings.Repeat("é", 29) + "_test"
	s.Less(len([]rune(name)), 63)

	s.Panics(func() { Database(dsnFor(name), "") })
}

func (s *DatabaseSuite) TestLoadDotEnvStopsAtRepoRoot() {
	outer := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(outer, ".env"), []byte("TESTENV_OUTER_LEAK=leaked\n"), 0o600))
	repo := filepath.Join(outer, "repo")
	pkg := filepath.Join(repo, "acceleration", "internal", "pkg")
	s.Require().NoError(os.MkdirAll(pkg, 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /tmp/x\n"), 0o600))

	s.T().Setenv("TESTENV_OUTER_LEAK", "")
	s.Require().NoError(os.Unsetenv("TESTENV_OUTER_LEAK"))
	loadDotEnvFrom(pkg)

	s.Empty(os.Getenv("TESTENV_OUTER_LEAK"), "a .env above the repo root must not be loaded")

	s.Require().NoError(os.WriteFile(filepath.Join(repo, ".env"), []byte("TESTENV_REPO_VAR=from-repo\n"), 0o600))
	s.T().Setenv("TESTENV_REPO_VAR", "")
	s.Require().NoError(os.Unsetenv("TESTENV_REPO_VAR"))
	loadDotEnvFrom(pkg)

	s.Equal("from-repo", os.Getenv("TESTENV_REPO_VAR"), "a .env inside the repo root is still loaded")
}

type CallingZoneSuite struct {
	suite.Suite
}

func TestCallingZoneSuite(t *testing.T) {
	suite.Run(t, new(CallingZoneSuite))
}

func (s *CallingZoneSuite) TestACampaignOpenAllDayIsOpenAMinuteAfterAnyTimeOfTheDay() {
	hours := campaign.LegacyCallingHours()
	// A machine's clock is in its own zone, which is not UTC.
	machine := time.FixedZone("UTC+5", 5*60*60)
	for minute := range 24 * 60 {
		now := time.Date(2026, time.December, 14, 0, minute, 30, 0, time.UTC).In(machine)
		hours.TimeZone.Fixed = CallingZone(now)

		s.Truef(hours.Open(now.Add(time.Minute), hours.Zone("", "")), "a minute after %s", now.Format(time.TimeOnly))
	}
}
