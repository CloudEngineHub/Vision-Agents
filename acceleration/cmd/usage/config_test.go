package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
)

func environment(variables ...string) func() []string {
	return func() []string { return variables }
}

func TestTheServiceReadsItsSettingsFromTheEnvironment(t *testing.T) {
	loaded, err := load(environment(
		"USAGE_POSTGRES_DSN=postgres://usage", "USAGE_INGEST_TOKEN=secret", "USAGE_REDIS_URL=redis://valkey:6379",
		"USAGE_METRICS_ADDR=:9090", "USAGE_MANAGE_KEY=manage", "USAGE_TIERS_FILE=/etc/usage/tiers.json", "ROUTER_ADDR=:1",
	))

	require.NoError(t, err)
	require.Equal(t, settings{
		Addr: ":8070", MetricsAddr: ":9090", PostgresDSN: "postgres://usage", IngestToken: "secret", RedisURL: "redis://valkey:6379",
		ManageKey: "manage", TiersFile: "/etc/usage/tiers.json",
	}, loaded)
}

func TestTheServiceRefusesToStartWithoutItsDatabase(t *testing.T) {
	_, err := load(environment("USAGE_INGEST_TOKEN=secret"))

	require.ErrorContains(t, err, "USAGE_POSTGRES_DSN is required")
}

func TestTheServiceRefusesToStartWithoutAnIngestToken(t *testing.T) {
	_, err := load(environment("USAGE_POSTGRES_DSN=postgres://usage"))

	require.ErrorContains(t, err, "USAGE_INGEST_TOKEN is required")
}

func TestTheManageKeyIsNeverTheIngestToken(t *testing.T) {
	_, err := load(environment("USAGE_POSTGRES_DSN=postgres://usage", "USAGE_INGEST_TOKEN=secret", "USAGE_MANAGE_KEY=secret"))

	require.ErrorContains(t, err, "USAGE_MANAGE_KEY cannot be USAGE_INGEST_TOKEN")
}

func TestTiersCheckAcceptsTheDevelopmentTierFile(t *testing.T) {
	var out bytes.Buffer

	err := tiers(context.Background(), []string{"check", "--file", "../../tiers/dev.json"}, environment(), &out)

	require.NoError(t, err)
	require.Equal(t, "../../tiers/dev.json: 2 tiers: default, tier-a\n", out.String())
}

func TestTiersCheckNamesTheFileAndTheTierOfItsFirstError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tiers.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"tiers": [{"name": "tier-a", "fail_mode": "sometimes"}]}`), 0o600))

	err := tiers(context.Background(), []string{"check", "--file", path}, environment(), &bytes.Buffer{})

	require.ErrorContains(t, err, path)
	require.ErrorContains(t, err, `tier "tier-a"`)
	require.ErrorContains(t, err, `fail_mode "sometimes" is not closed or open`)
}

// keptTiersAdvice is the second sentence of the error the dry run ends with when the next start keeps a tier.
const keptTiersAdvice = "Set each through the management API; for one that differs, you can also change the tier file to match"

func TestTiersSyncOnlyRunsDry(t *testing.T) {
	err := tiers(context.Background(), []string{"sync"}, environment("USAGE_POSTGRES_DSN=postgres://usage"), &bytes.Buffer{})

	require.EqualError(t, err, "usage: tiers sync takes --dry-run: the service syncs the tiers itself as it starts")
}

func TestTiersSyncDryRunSucceedsWhenTheStartOnlyTakesTiersBack(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{TakenBack: []string{"tier-b", "tier-c"}})

	require.NoError(t, err)
	require.Equal(t, "the next start takes back: tier-b, tier-c\n", out.String())
}

func TestTiersSyncDryRunSucceedsWhenTheStartOnlyUpdatesTiers(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{Updated: []ledger.TierChange{
		{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1"},
		{Name: "tier-b", Settings: []string{"limits.channels"}, UpdatedBy: "usage v1"},
	}})

	require.NoError(t, err)
	require.Equal(t, "the next start updates tier-a to the tier file (differs: fail_mode)\n"+
		"the next start updates tier-b to the tier file (differs: limits.channels)\n", out.String())
}

func TestTiersSyncDryRunSucceedsWhenTheStartOnlyAddsTiers(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{Added: []string{"tier-b", "tier-c"}})

	require.NoError(t, err)
	require.Equal(t, "the next start adds: tier-b, tier-c\n", out.String())
}

func TestTiersSyncDryRunSucceedsWhenTheStartChangesNoTier(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{})

	require.NoError(t, err)
	require.Equal(t, "the next start changes no tier\n", out.String())
}

func TestTiersSyncDryRunSaysWhenASeedRecordCouldNotBeRead(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{Kept: []ledger.TierChange{
		{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1", Unreadable: ledger.UnreadableSeedRecord},
		{Name: "tier-b", Settings: []string{"limits.sandbox"}, UpdatedBy: "staff-2"},
	}})

	require.Equal(t, "the next start keeps tier-a, since its seed record could not be read (updated_by: usage v1; differs: fail_mode)\n"+
		"the next start keeps tier-b, which a start did not write last (updated_by: staff-2; differs: limits.sandbox)\n", out.String())
	require.Error(t, err)
}

func TestTiersSyncDryRunSaysWhenStoredSettingsCouldNotBeRead(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{Kept: []ledger.TierChange{
		{Name: "tier-a", UpdatedBy: "staff-1", Unreadable: ledger.UnreadableStoredSettings},
	}})

	require.Equal(t, "the next start keeps tier-a, since its stored settings could not be read (updated_by: staff-1)\n", out.String())
	require.EqualError(t, err, "usage: the next start keeps these tiers as they are, since each differs from the tier file or could not be read (tier-a). "+
		keptTiersAdvice)
}

func TestTiersSyncDryRunNamesEveryUpdatedAndKeptTier(t *testing.T) {
	var out bytes.Buffer

	err := printTierSync(&out, ledger.TierSync{
		Updated: []ledger.TierChange{
			{Name: "tier-a", Settings: []string{"fail_mode"}, UpdatedBy: "usage v1"},
			{Name: "tier-b", Settings: []string{"limits.channels"}, UpdatedBy: "usage v1"},
		},
		Kept: []ledger.TierChange{
			{Name: "tier-c", Settings: []string{"fail_mode"}, UpdatedBy: "staff-1"},
			{Name: "tier-d", Settings: []string{"limits.sandbox"}, UpdatedBy: "staff-2"},
		},
	})

	require.Equal(t, "the next start updates tier-a to the tier file (differs: fail_mode)\n"+
		"the next start updates tier-b to the tier file (differs: limits.channels)\n"+
		"the next start keeps tier-c, which a start did not write last (updated_by: staff-1; differs: fail_mode)\n"+
		"the next start keeps tier-d, which a start did not write last (updated_by: staff-2; differs: limits.sandbox)\n", out.String())
	require.EqualError(t, err, "usage: the next start keeps these tiers as they are, since each differs from the tier file or could not be read (tier-c, tier-d). "+
		keptTiersAdvice)
}
