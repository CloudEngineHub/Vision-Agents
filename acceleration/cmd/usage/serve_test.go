//go:build integration

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/usage"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/ledger"
	"github.com/GetStream/Vision-Agents/acceleration/internal/usage/usagetest"
)

// ServeSuite runs the whole service, as the binary does, on a database of its own.
type ServeSuite struct {
	suite.Suite
	dsn string
}

func TestServeSuite(t *testing.T) {
	suite.Run(t, new(ServeSuite))
}

func (s *ServeSuite) SetupSuite() {
	s.dsn = usagetest.Database(s.T(), "usage_cmd")
}

func (s *ServeSuite) SetupTest() {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	usagetest.Empty(s.T(), opened)
}

// start serves the service with settings until the test ends, once it answers.
func (s *ServeSuite) start(settings settings) string {
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, settings, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	s.T().Cleanup(func() {
		stop()
		<-stopped
	})
	base := "http://" + settings.Addr
	s.Require().Eventually(func() bool {
		response, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond)
	return base
}

func (s *ServeSuite) TestTheServiceSeedsItsTierFileAndServesTheManagementAPI() {
	base := s.start(settings{
		Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token", ManageKey: "manage", TiersFile: "../../tiers/dev.json",
	})

	request, err := http.NewRequest(http.MethodGet, base+"/v1/manage/tiers", nil)
	s.Require().NoError(err)
	request.Header.Set("X-Manage-Key", "manage")
	request.Header.Set("X-Stream-Actor-Id", "operator")
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	defer response.Body.Close() //nolint:errcheck // read-only body

	s.Require().Equal(http.StatusOK, response.StatusCode)
	var list struct {
		Tiers []usage.Tier `json:"tiers"`
	}
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&list))
	file, err := ledger.ReadTierFile("../../tiers/dev.json")
	s.Require().NoError(err)
	s.Equal(file.Tiers, list.Tiers)
}

func (s *ServeSuite) TestWithoutATierFileTheBuiltInDefaultIsSeeded() {
	base := s.start(settings{Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token"})

	response, err := http.Get(base + "/v1/manage/tiers")
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Equal(http.StatusNotFound, response.StatusCode, "no manage key, no management API")
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	tiers, err := opened.Tiers(context.Background())
	s.Require().NoError(err)
	s.Equal([]usage.Tier{usage.BuiltInDefaultTier()}, tiers)
}

func (s *ServeSuite) TestABadTierFileStopsTheStart() {
	path := filepath.Join(s.T().TempDir(), "tiers.json")
	s.Require().NoError(os.WriteFile(path, []byte(`{"tiers": [{"name": "tier-a", "fail_mode": "open"}, {"name": "tier-a", "fail_mode": "open"}]}`), 0o600))

	err := serve(context.Background(), settings{Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token", TiersFile: path},
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	s.Require().ErrorContains(err, path)
	s.Require().ErrorContains(err, `tier "tier-a" is named twice`)
}

func (s *ServeSuite) TestASignalWhileTheServiceWaitsToMigrateStopsItCleanly() {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	usagetest.HoldMigrateLock(s.T(), opened.DB())
	ctx, signal := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, signal)
	var logged bytes.Buffer

	err = serve(ctx, settings{Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token"}, slog.New(slog.NewTextHandler(&logged, nil)))

	s.NoError(err)
	s.Contains(logged.String(), `level=INFO msg="usage service stopped while it waited to migrate"`)
}

func (s *ServeSuite) TestAMigrationFailureIsNotHiddenBehindASignal() {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	defer opened.Close() //nolint:errcheck // a pool the test is done with
	usagetest.HoldMigrateLock(s.T(), opened.DB())
	ctx, stop := context.WithCancelCause(context.Background())
	time.AfterFunc(500*time.Millisecond, func() { stop(errors.New("migration broke")) })
	var logged bytes.Buffer

	err = serve(ctx, settings{Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token"}, slog.New(slog.NewTextHandler(&logged, nil)))

	s.ErrorContains(err, "migration broke")
	s.NotContains(logged.String(), "stopped while it waited to migrate")
}

func (s *ServeSuite) TestTiersSyncDryRunPrintsWhatTheNextStartAdds() {
	environ := environment("USAGE_POSTGRES_DSN="+s.dsn, "USAGE_TIERS_FILE=../../tiers/dev.json")
	var before, after bytes.Buffer

	s.Require().NoError(tiers(context.Background(), []string{"sync", "--dry-run"}, environ, &before))
	s.start(settings{Addr: s.freeAddress(), PostgresDSN: s.dsn, IngestToken: "token", TiersFile: "../../tiers/dev.json"})
	s.Require().NoError(tiers(context.Background(), []string{"sync", "--dry-run"}, environ, &after))

	s.Equal("the next start adds: default, tier-a\n", before.String())
	s.Equal("the next start changes no tier\n", after.String())
}

// withoutTimes is a text logger that writes to out and leaves out each line's time.
func withoutTimes(out io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return attr
	}}))
}

// driftFromTheDevTiers writes a tier file with the tiers of tiers/dev.json and tier-b, and rows that differ from it:
// tier-a as an earlier start wrote it, default as a person set it through the management API, and tier-b as a person
// set it to the file's values. It returns the ledger, the file and the file's path.
func (s *ServeSuite) driftFromTheDevTiers() (*ledger.Ledger, *ledger.TierFile, string) {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })
	file, err := ledger.ReadTierFile("../../tiers/dev.json")
	s.Require().NoError(err)
	tierB := usage.Tier{Name: "tier-b", FailMode: usage.FailOpen, Limits: usage.Limits{LowBalanceMicros: new(int64(5))}}
	file.Tiers = append(file.Tiers, tierB)
	data, err := json.Marshal(file)
	s.Require().NoError(err)
	path := filepath.Join(s.T().TempDir(), "tiers.json")
	s.Require().NoError(os.WriteFile(path, data, 0o600))
	earlier := &ledger.TierFile{Tiers: []usage.Tier{file.Tiers[0], {Name: "tier-a", FailMode: usage.FailClosed}}}
	_, err = opened.SyncTiers(context.Background(), earlier, "v1")
	s.Require().NoError(err)
	for _, tier := range []usage.Tier{{Name: usage.DefaultTier, FailMode: usage.FailOpen}, tierB} {
		_, err = opened.SetTier(context.Background(), tier, ledger.Actor{ID: "staff-1"})
		s.Require().NoError(err)
	}
	return opened, file, path
}

func (s *ServeSuite) TestTiersSyncDryRunPrintsUpdatesAndFailsOnATierTheStartKeeps() {
	_, _, path := s.driftFromTheDevTiers()
	var out bytes.Buffer

	err := tiers(context.Background(), []string{"sync", "--dry-run"},
		environment("USAGE_POSTGRES_DSN="+s.dsn, "USAGE_TIERS_FILE="+path), &out)

	s.Equal("the next start updates tier-a to the tier file "+
		"(differs: fail_mode, limits.channels, limits.low_balance_micros, limits.sandbox, limits.spend_hard_limit)\n"+
		"the next start takes back: tier-b\n"+
		"the next start keeps default, which a start did not write last "+
		"(updated_by: staff-1; differs: fail_mode, limits.channels, limits.low_balance_micros, limits.sandbox)\n", out.String())
	s.EqualError(err, "usage: the next start keeps these tiers as they are, since each differs from the tier file or could not be read (default). "+
		keptTiersAdvice)
}

func (s *ServeSuite) TestEveryStartLogsTheTiersItKeepsAndTheFirstTheTiersItUpdates() {
	opened, file, _ := s.driftFromTheDevTiers()
	var first, second bytes.Buffer
	var wg sync.WaitGroup

	seedTiers(context.Background(), opened, file, withoutTimes(&first), &wg)
	seedTiers(context.Background(), opened, file, withoutTimes(&second), &wg)
	wg.Wait()

	kept := `level=WARN msg="kept a tier that differs from the tier file, since a start did not write it last" ` +
		`tier=default updated_by=staff-1 settings="[fail_mode limits.channels limits.low_balance_micros limits.sandbox]"` + "\n"
	s.Equal(`level=INFO msg="updated a tier to the tier file" tier=tier-a `+
		`settings="[fail_mode limits.channels limits.low_balance_micros limits.sandbox limits.spend_hard_limit]"`+"\n"+
		`level=INFO msg="took back tiers that equal the tier file" tiers=[tier-b]`+"\n"+kept, first.String())
	s.Equal(kept, second.String())
	tier, found, err := opened.Tier(context.Background(), "tier-a")
	s.Require().NoError(err)
	s.True(found)
	s.Equal(file.Tiers[1], tier)
}

func (s *ServeSuite) TestTheStartLogsEveryTierItUpdatesAndEveryTierItKeeps() {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })
	names := []string{"tier-a", "tier-b", "tier-c", "tier-d"}
	earlier := &ledger.TierFile{}
	later := &ledger.TierFile{}
	for _, name := range names {
		earlier.Tiers = append(earlier.Tiers, usage.Tier{Name: name, FailMode: usage.FailOpen})
		later.Tiers = append(later.Tiers, usage.Tier{Name: name, FailMode: usage.FailClosed})
	}
	_, err = opened.SyncTiers(context.Background(), earlier, "v1")
	s.Require().NoError(err)
	for _, name := range names[2:] {
		_, err = opened.SetTier(context.Background(), usage.Tier{Name: name, FailMode: usage.FailOpen, Limits: usage.Limits{LowBalanceMicros: new(int64(2))}}, ledger.Actor{ID: "staff-1"})
		s.Require().NoError(err)
	}
	var logged bytes.Buffer
	var wg sync.WaitGroup

	seedTiers(context.Background(), opened, later, withoutTimes(&logged), &wg)
	wg.Wait()

	s.Equal(`level=INFO msg="updated a tier to the tier file" tier=tier-a settings=[fail_mode]`+"\n"+
		`level=INFO msg="updated a tier to the tier file" tier=tier-b settings=[fail_mode]`+"\n"+
		`level=WARN msg="kept a tier that differs from the tier file, since a start did not write it last" tier=tier-c updated_by=staff-1 settings="[fail_mode limits.low_balance_micros]"`+"\n"+
		`level=WARN msg="kept a tier that differs from the tier file, since a start did not write it last" tier=tier-d updated_by=staff-1 settings="[fail_mode limits.low_balance_micros]"`+"\n", logged.String())
}

// seedDevTiers seeds the tiers of tiers/dev.json as release v1 and returns the ledger and the file.
func (s *ServeSuite) seedDevTiers() (*ledger.Ledger, *ledger.TierFile) {
	opened, err := ledger.Open(ledger.Options{DSN: s.dsn})
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = opened.Close() })
	file, err := ledger.ReadTierFile("../../tiers/dev.json")
	s.Require().NoError(err)
	_, err = opened.SyncTiers(context.Background(), file, "v1")
	s.Require().NoError(err)
	return opened, file
}

// flipped is the tier file with every tier's fail mode flipped, so each tier differs from its row, written to a file
// whose path it returns.
func (s *ServeSuite) flipped(file *ledger.TierFile) (*ledger.TierFile, string) {
	changed := &ledger.TierFile{Tiers: slices.Clone(file.Tiers)}
	for i := range changed.Tiers {
		changed.Tiers[i].FailMode = usage.FailClosed
		if file.Tiers[i].FailMode == usage.FailClosed {
			changed.Tiers[i].FailMode = usage.FailOpen
		}
	}
	return changed, s.writeTierFile(changed)
}

func (s *ServeSuite) writeTierFile(file *ledger.TierFile) string {
	data, err := json.Marshal(file)
	s.Require().NoError(err)
	path := filepath.Join(s.T().TempDir(), "tiers.json")
	s.Require().NoError(os.WriteFile(path, data, 0o600))
	return path
}

// unreadableSeedAuditOfTheFirstTier seeds the tiers of tiers/dev.json, adds a seed audit of its first tier that does
// not decode, and writes a tier file that flips both tiers' fail modes. It returns the ledger, the file and its path.
func (s *ServeSuite) unreadableSeedAuditOfTheFirstTier() (*ledger.Ledger, *ledger.TierFile, string) {
	opened, file := s.seedDevTiers()
	_, err := opened.DB().NewInsert().Model(&ledger.ManageAudit{
		Actor: "usage v1", Action: ledger.ActionSeedTier, Before: json.RawMessage(`{}`),
		After: json.RawMessage(`{"name": "` + file.Tiers[0].Name + `", "fail_mode": 5}`),
	}).Exec(context.Background())
	s.Require().NoError(err)
	changed, path := s.flipped(file)
	return opened, changed, path
}

// unreadableRowOfTheFirstTier seeds the tiers of tiers/dev.json, stores limits that do not decode in the row of its
// first tier, and writes a tier file that flips both tiers' fail modes and adds a tier with no row. It returns the
// ledger, the file and its path.
func (s *ServeSuite) unreadableRowOfTheFirstTier() (*ledger.Ledger, *ledger.TierFile, string) {
	opened, file := s.seedDevTiers()
	_, err := opened.DB().NewUpdate().Model((*ledger.Tier)(nil)).
		Set("limits = ?::jsonb", `{"low_balance_micros": "x"}`).Where("name = ?", file.Tiers[0].Name).Exec(context.Background())
	s.Require().NoError(err)
	changed, _ := s.flipped(file)
	changed.Tiers = append(changed.Tiers, usage.Tier{Name: "tier-new", FailMode: usage.FailOpen})
	return opened, changed, s.writeTierFile(changed)
}

func (s *ServeSuite) TestTiersSyncDryRunKeepsOnlyTheTierWhoseSeedRecordIsUnreadable() {
	_, changed, path := s.unreadableSeedAuditOfTheFirstTier()
	var out bytes.Buffer

	err := tiers(context.Background(), []string{"sync", "--dry-run"},
		environment("USAGE_POSTGRES_DSN="+s.dsn, "USAGE_TIERS_FILE="+path), &out)

	s.Equal("the next start updates "+changed.Tiers[1].Name+" to the tier file (differs: fail_mode)\n"+
		"the next start keeps "+changed.Tiers[0].Name+", since its seed record could not be read (updated_by: usage v1; differs: fail_mode)\n", out.String())
	s.EqualError(err, "usage: the next start keeps these tiers as they are, since each differs from the tier file or could not be read ("+changed.Tiers[0].Name+"). "+
		keptTiersAdvice)
}

func (s *ServeSuite) TestTiersSyncDryRunKeepsOnlyTheTierWhoseStoredSettingsAreUnreadable() {
	_, changed, path := s.unreadableRowOfTheFirstTier()
	var out bytes.Buffer

	err := tiers(context.Background(), []string{"sync", "--dry-run"},
		environment("USAGE_POSTGRES_DSN="+s.dsn, "USAGE_TIERS_FILE="+path), &out)

	s.Equal("the next start adds: tier-new\n"+
		"the next start updates "+changed.Tiers[1].Name+" to the tier file (differs: fail_mode)\n"+
		"the next start keeps "+changed.Tiers[0].Name+", since its stored settings could not be read (updated_by: usage v1)\n", out.String())
	s.EqualError(err, "usage: the next start keeps these tiers as they are, since each differs from the tier file or could not be read ("+changed.Tiers[0].Name+"). "+
		keptTiersAdvice)
}

func (s *ServeSuite) TestTheStartLogsTheTierWhoseStoredSettingsAreUnreadableAndSyncsTheRest() {
	opened, changed, _ := s.unreadableRowOfTheFirstTier()
	var logged bytes.Buffer
	var wg sync.WaitGroup

	seedTiers(context.Background(), opened, changed, withoutTimes(&logged), &wg)
	wg.Wait()

	s.Equal(`level=INFO msg="seeded tiers" tiers=[tier-new]`+"\n"+
		`level=INFO msg="updated a tier to the tier file" tier=`+changed.Tiers[1].Name+` settings=[fail_mode]`+"\n"+
		`level=WARN msg="kept a tier, since its stored settings could not be read" tier=`+changed.Tiers[0].Name+` updated_by="usage v1"`+"\n", logged.String())
	// Read the rows directly: Tier also reads the default tier's row, which is the unreadable one here.
	for _, want := range []usage.Tier{changed.Tiers[1], changed.Tiers[2]} {
		var row ledger.Tier
		s.Require().NoError(opened.DB().NewSelect().Model(&row).Where("name = ?", want.Name).Scan(context.Background()))
		s.Equal(want, row.Contract())
	}
}

func (s *ServeSuite) TestTheStartLogsTheTierWhoseSeedRecordIsUnreadableAndSyncsTheRest() {
	opened, changed, _ := s.unreadableSeedAuditOfTheFirstTier()
	var logged bytes.Buffer
	var wg sync.WaitGroup

	seedTiers(context.Background(), opened, changed, withoutTimes(&logged), &wg)
	wg.Wait()

	s.Equal(`level=INFO msg="updated a tier to the tier file" tier=`+changed.Tiers[1].Name+` settings=[fail_mode]`+"\n"+
		`level=WARN msg="kept a tier that differs from the tier file, since its seed record could not be read" tier=`+changed.Tiers[0].Name+
		` updated_by="usage v1" settings=[fail_mode]`+"\n", logged.String())
	tier, found, err := opened.Tier(context.Background(), changed.Tiers[1].Name)
	s.Require().NoError(err)
	s.True(found)
	s.Equal(changed.Tiers[1], tier)
}

// freeAddress is a local address nothing listens on.
func (s *ServeSuite) freeAddress() string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	defer listener.Close() //nolint:errcheck // only its port was wanted
	return listener.Addr().String()
}

func (s *ServeSuite) TestTheServiceRecordsServesMetricsAndDrainsOnSignal() {
	settings := settings{
		Addr: s.freeAddress(), MetricsAddr: s.freeAddress(), PostgresDSN: s.dsn,
		IngestToken: "token", RedisURL: usagetest.RedisURL(s.T()),
	}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- serve(ctx, settings, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	base := "http://" + settings.Addr
	s.Eventually(func() bool {
		response, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond)

	client, err := usage.NewClient(usage.ClientOptions{URL: base, Token: "token"})
	s.Require().NoError(err)
	organization := usagetest.Organization()
	defer usagetest.Forget(s.T(), usagetest.Redis(s.T()), organization)
	ack, err := client.Ship(context.Background(), []usage.Event{usagetest.Event(organization)})
	s.Require().NoError(err)
	s.Equal(1, ack.Accepted)

	response, err := http.Get("http://" + settings.MetricsAddr + "/metrics")
	s.Require().NoError(err)
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(response.Body.Close())
	s.Require().NoError(err)
	s.True(bytes.Contains(body, []byte("usage_events_written_total")), "the service's metrics are served")
	s.True(bytes.Contains(body, []byte("usage_windows_upserted_total")), "and the ledger's")

	_, port, err := net.SplitHostPort(settings.Addr)
	s.Require().NoError(err)
	s.NoError(healthcheck(":"+port), "the container's health check reaches it")

	stop()
	select {
	case err := <-stopped:
		s.NoError(err)
	case <-time.After(drainTimeout + 5*time.Second):
		s.Fail("the service did not stop after its drain")
	}
	_, err = http.Get(base + "/healthz")
	s.Error(err, "nothing listens once it has stopped")
	s.Error(healthcheck(settings.Addr))
}

// TestEveryListenerClosesAnIdleConnection starts the service with its API and metrics
// listeners and both idle timeouts shortened, and sends one request on a keep-alive connection
// to each. The server must then close the connection. A server that loses its IdleTimeout, or
// has it overwritten in serve after its literal, keeps the connection open and the read times
// out.
func (s *ServeSuite) TestEveryListenerClosesAnIdleConnection() {
	previous, previousMetrics := idleTimeout, metricsIdleTimeout
	// 300 ms is far under the 20 s read deadline below, so a closed connection shows quickly and
	// a kept-open one fails the test.
	idleTimeout, metricsIdleTimeout = 300*time.Millisecond, 300*time.Millisecond
	s.T().Cleanup(func() { idleTimeout, metricsIdleTimeout = previous, previousMetrics })
	// 20000-32767 is below the ephemeral ranges of Linux (32768-60999) and macOS (49152-65535),
	// so the service's own Postgres connections do not take a port before serve listens on it.
	// The process id spreads parallel packages over the range (as cmd/router/idletimeout_test.go).
	apiAddr, metricsAddr := s.freeAddressPair(20000 + (os.Getpid()%2000)*6)
	settings := settings{Addr: apiAddr, MetricsAddr: metricsAddr, PostgresDSN: s.dsn, IngestToken: "token"}
	s.start(settings)

	listeners := []struct{ name, addr, path string }{
		{"api", settings.Addr, "/healthz"},
		{"metrics", settings.MetricsAddr, "/metrics"},
	}
	for _, listener := range listeners {
		s.Run(listener.name, func() {
			conn := s.dialWhenListening(listener.addr)
			defer conn.Close() //nolint:errcheck // the test is ending
			reader := bufio.NewReader(conn)

			_, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", listener.path)
			s.Require().NoError(err)
			response, err := http.ReadResponse(reader, nil)
			s.Require().NoError(err)
			_, err = io.Copy(io.Discard, response.Body)
			s.Require().NoError(err)
			s.Require().NoError(response.Body.Close())
			s.Require().Equal(http.StatusOK, response.StatusCode)

			// 20 s is generous for a starved CI runner (the router's test saw a stalled VM overrun
			// 5 s) and stays under readTimeout, 30 s: a server whose IdleTimeout is zero falls back
			// to its ReadTimeout (net/http Server.IdleTimeout doc), so the API server would close
			// the connection then and pass a longer wait.
			s.Require().NoError(conn.SetReadDeadline(time.Now().Add(20 * time.Second)))
			_, err = reader.ReadByte()
			s.True(errors.Is(err, io.EOF), "the server held an idle connection open: %v", err)
		})
	}
}

// TestEveryListenerClosesTheConnectionOfAClientThatReadsNothing starts the service with its send timeout shortened. A
// client sends requests to the API and the metrics listener and reads none of the answers. Once they fill the buffers,
// a write waits for the send timeout with no byte taken, and the server must close the connection, which fails the
// client's next write. Without the timeout the server waits in that write for as long as the client keeps the
// connection, and the client's own write deadline passes.
func (s *ServeSuite) TestEveryListenerClosesTheConnectionOfAClientThatReadsNothing() {
	s.shorten(&sendTimeout, 300*time.Millisecond)
	apiAddr, metricsAddr := s.freeAddressPair(20000 + (os.Getpid()%2000)*6)
	s.start(settings{Addr: apiAddr, MetricsAddr: metricsAddr, PostgresDSN: s.dsn, IngestToken: "token"})

	for _, listener := range []struct{ name, addr, path string }{{"api", apiAddr, "/healthz"}, {"metrics", metricsAddr, "/metrics"}} {
		s.Run(listener.name, func() {
			conn := s.dialWhenListening(listener.addr)
			defer conn.Close() //nolint:errcheck // the test is ending
			s.Require().NoError(conn.SetWriteDeadline(time.Now().Add(30 * time.Second)))
			requests := strings.Repeat(fmt.Sprintf("GET %s HTTP/1.1\r\nHost: x\r\n\r\n", listener.path), 20000)
			var err error
			for err == nil {
				_, err = io.WriteString(conn, requests)
			}
			s.False(errors.Is(err, os.ErrDeadlineExceeded), "the server held the connection of a client that reads nothing")
		})
	}
}

// TestAClientThatReadsSlowlyButSteadilyGetsEveryAnswerFromTheMetricsListenerAsOnBase is the control: a client asks for
// the metrics page 4000 times at once, about 54 MB, more than the buffers of both ends hold, and reads 256 KiB every
// 10 ms, so the transfer lasts several times the send timeout. Every answer must arrive, as on base 477f66396.
//
// The pace keeps each write far from the cut. At 64 KiB every 20 ms, a write on Linux could wait the whole 300 ms and
// be cut, since Linux wakes a writer blocked on a full send buffer only once about a third of it has drained.
// No write waits that long now, so this test no longer reaches the retry after a write that took some bytes.
// TestAClientThatTakesAByteNowAndThenGetsTheWholeAnswer in internal/slowclient covers that retry.
func (s *ServeSuite) TestAClientThatReadsSlowlyButSteadilyGetsEveryAnswerFromTheMetricsListenerAsOnBase() {
	s.shorten(&sendTimeout, 300*time.Millisecond)
	apiAddr, metricsAddr := s.freeAddressPair(20000 + (os.Getpid()%2000)*6)
	s.start(settings{Addr: apiAddr, MetricsAddr: metricsAddr, PostgresDSN: s.dsn, IngestToken: "token"})
	conn := s.dialWhenListening(metricsAddr)
	defer conn.Close() //nolint:errcheck // the test is ending
	// Cap the receive buffer as the router's copy of this test does. Without the cap, the server's writes waited longer.
	if tcp, ok := conn.(*net.TCPConn); ok {
		s.Require().NoError(tcp.SetReadBuffer(256 << 10))
	}
	s.Require().NoError(conn.SetDeadline(time.Now().Add(60 * time.Second)))
	const asked = 4000
	go func() { _, _ = io.WriteString(conn, strings.Repeat("GET /metrics HTTP/1.1\r\nHost: x\r\n\r\n", asked)) }()
	answers := bufio.NewReaderSize(&pacedReader{conn: conn}, 256<<10)
	started := time.Now()

	for i := range asked {
		response, err := http.ReadResponse(answers, nil)
		s.Require().NoError(err, "answer %d", i)
		s.Require().Equal(http.StatusOK, response.StatusCode)
		_, err = io.Copy(io.Discard, response.Body)
		s.Require().NoError(err, "answer %d", i)
	}

	s.Greater(time.Since(started), 3*300*time.Millisecond)
}

// pacedReader reads at most 256 KiB every 10 ms.
type pacedReader struct{ conn net.Conn }

func (r *pacedReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Millisecond)
	return r.conn.Read(p[:min(len(p), 256<<10)])
}

// shorten sets *timeout to value until the test ends.
func (s *ServeSuite) shorten(timeout *time.Duration, value time.Duration) {
	previous := *timeout
	*timeout = value
	s.T().Cleanup(func() { *timeout = previous })
}

// TestFreeAddressPairDiffers holds the first candidate port, which pushes the API address on to
// the next port. The metrics address must still differ from it: scanning from the same start
// would have both addresses land on that next port.
func (s *ServeSuite) TestFreeAddressPairDiffers() {
	port := s.freePort(20000 + (os.Getpid()%2000)*6)
	held, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	s.Require().NoError(err)
	defer held.Close() //nolint:errcheck // the test is ending
	apiAddr, metricsAddr := s.freeAddressPair(port)
	s.NotEqual(apiAddr, metricsAddr)
}

// freeAddressPair is two different local addresses that nothing listens on, found by scanning
// from port up to 32767 and wrapping to 20000. The second scan starts after the first address.
func (s *ServeSuite) freeAddressPair(port int) (string, string) {
	apiPort := s.freePort(port)
	return fmt.Sprintf("127.0.0.1:%d", apiPort), fmt.Sprintf("127.0.0.1:%d", s.freePort(apiPort+1))
}

func (s *ServeSuite) freePort(from int) int {
	for i := 0; i < 32768-20000; i++ {
		port := 20000 + (from-20000+i)%(32768-20000)
		opened, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		s.Require().NoError(opened.Close())
		return port
	}
	s.FailNow("no free port in 20000-32767")
	return 0
}

// dialWhenListening connects to addr once something listens there: serve starts the metrics
// listener in a goroutine of its own, so it can still be starting when the API answers.
func (s *ServeSuite) dialWhenListening(addr string) net.Conn {
	// 10 s matches the healthz wait in start.
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			return conn
		}
		s.Require().True(time.Now().Before(deadline), "nothing listened on %s: %v", addr, err)
		time.Sleep(50 * time.Millisecond)
	}
}
