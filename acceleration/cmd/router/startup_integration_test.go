//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/rueidis"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/auth"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dlc"
	dlctelnyx "github.com/GetStream/Vision-Agents/acceleration/internal/dlc/telnyx"
	"github.com/GetStream/Vision-Agents/acceleration/internal/node"
	"github.com/GetStream/Vision-Agents/acceleration/internal/phone"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
	"github.com/GetStream/Vision-Agents/acceleration/internal/twiliosig"
)

// RouterStartSuite starts the router as its serve command does, on a database of the suite's
// own, and stops it with the signal a deployment sends.
type RouterStartSuite struct {
	suite.Suite
	ctx      context.Context
	settings config.Config
	db       *store.Store
}

func TestRouterStartSuite(t *testing.T) {
	suite.Run(t, new(RouterStartSuite))
}

func (s *RouterStartSuite) SetupTest() {
	clearKeySources(s.T())
}

func (s *RouterStartSuite) SetupSuite() {
	dsn := os.Getenv(dsnEnvVar)
	if dsn == "" {
		s.T().Skipf("%s not set", dsnEnvVar)
	}
	s.ctx = context.Background()
	s.settings = config.Defaults()
	s.settings.Postgres.DSN = testenv.Database(dsn, "start")
	s.settings.Addr = "127.0.0.1:0"
	s.settings.Permissions.Mode = config.PermissionsEnforce
	// api_key, the default, wants a keyring to seal the keys it issues; a router of no
	// customer needs none.
	s.settings.Development = true
	s.settings.Auth.Mode = string(auth.NoAuth)
	// The router migrates the database itself; opening it here first is what lets the test
	// store the rows it ages before the router starts.
	db, err := openStore(s.ctx, s.settings)
	s.Require().NoError(err)
	s.T().Cleanup(func() { db.Close() })
	s.db = db
}

func (s *RouterStartSuite) noauthToken(customer string) string {
	tok, err := auth.UnsignedToken(auth.TokenClaims{
		Kind:           auth.KindServer,
		AppID:          customer,
		OrganizationID: "org-" + customer,
	})
	s.Require().NoError(err)
	return tok
}

// The prunes and the redaction run as the router starts, not a day, an hour or ten minutes later.
func (s *RouterStartSuite) TestAStartingRouterPrunesAndRedactsWhatIsPastItsRetention() {
	customer := "customer-" + uuid.NewString()
	next := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	task := store.ScheduledTask{
		CustomerID: customer, ConfigID: "config-1", UserID: "user-1",
		CallerKind: store.UserKindAuthenticated, Title: "Stretch", Instructions: "Remind them to stretch.",
		StartLocal: next, Timezone: "UTC", NextRunAt: &next, State: store.ScheduledTaskActive, CreatedBy: "agent",
	}
	s.Require().NoError(s.db.ScheduledTasks.Insert(s.ctx, &task, 25))
	s.T().Cleanup(func() {
		s.NoError(s.db.ScheduledTasks.Delete(context.Background(), customer, task.ID))
	})
	_, err := s.db.GlobalDB().ExecContext(s.ctx, `
INSERT INTO scheduled_task_runs (id, task_id, customer_id, scheduled_for, trigger, state, finished_at)
VALUES (?, ?, ?, now() - interval '91 days', 'schedule', 'delivered', now() - make_interval(secs => ?))`,
		uuid.NewString(), task.ID, customer, (store.ScheduledTasksKept + 24*time.Hour).Seconds())
	s.Require().NoError(err)
	_, err = s.db.GlobalDB().ExecContext(s.ctx, `
INSERT INTO data_changes (customer_id, table_name, op, key, at)
VALUES (?, 'agent_configs', 'insert', '{}', now() - make_interval(secs => ?))`,
		customer, (s.settings.DataMove.Retention + 24*time.Hour).Seconds())
	s.Require().NoError(err)
	session := &store.AgentSession{ID: uuid.NewString(), CustomerID: customer, AgentName: "docs", ConfigID: "config-1",
		UserID: "user-1", CallerKind: store.UserKindAuthenticated, State: store.SessionClosed, CreatedAt: time.Now().UTC()}
	s.Require().NoError(s.db.Sessions.Upsert(s.ctx, session))
	response := uuid.NewString()
	s.Require().NoError(s.db.Responses.Insert(s.ctx, &store.AgentResponse{
		ID: response, SessionID: session.ID, CustomerID: customer, Said: "where is my order?", CreatedAt: time.Now().UTC(),
	}))
	due := time.Now().UTC().Add(-time.Hour)
	s.Require().NoError(s.db.ResponseItems.InsertMany(s.ctx, []store.AgentResponseItem{{
		ResponseID: response, SessionID: session.ID, Kind: store.ItemToolResult, ToolName: "orders",
		Text: `{"email":"someone@example.com"}`, At: time.Now().UTC(), RedactAt: &due,
	}}))
	left := func(query string) int {
		var n int
		s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx, query, customer).Scan(&n))
		return n
	}
	const (
		runs       = "SELECT count(*) FROM scheduled_task_runs WHERE customer_id = ?"
		changes    = "SELECT count(*) FROM data_changes WHERE customer_id = ?"
		unredacted = "SELECT count(*) FROM agent_response_items i JOIN agent_responses r ON r.id = i.response_id " +
			"WHERE r.customer_id = ? AND i.redact_at IS NOT NULL"
	)
	s.Require().Equal([]int{1, 1, 1}, []int{left(runs), left(changes), left(unredacted)})

	stop := s.start(s.settings)

	pruned := func() bool {
		return left(runs) == 0 && left(changes) == 0 && left(unredacted) == 0
	}
	// A router that stopped before it was told to fails here, and its error is in stop's.
	deadline := time.After(30 * time.Second)
	for !pruned() {
		select {
		case <-deadline:
			s.Require().Failf("what is past its retention is still there",
				"scheduled task runs %d, recorded changes %d, unredacted tool results %d", left(runs), left(changes), left(unredacted))
		case <-time.After(50 * time.Millisecond):
		}
	}
	s.Require().NoError(stop())
}

// The router starts the sweep of the Daytona secrets a crashed router left behind, and a sweep
// still running ends when the router is told to stop.
func (s *RouterStartSuite) TestAStartingRouterSweepsSecretsUntilItStops() {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	// Its own prefix, so a run beside it on the same Redis has its own sweep lease.
	prefix := "boot" + strings.ToLower(rand.Text())
	listing, ended, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	signal := func(c chan struct{}) {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	daytona := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The SDK's client also opens Daytona's event socket, which the sweep never uses.
		if r.URL.Path != "/api/secret/paginated" || r.URL.Query().Get("name") != "va_"+prefix+"_" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// The list is held, so the sweep is still running when the router is told to stop.
		signal(listing)
		select {
		case <-r.Context().Done():
			signal(ended)
		case <-release:
		}
	}))
	s.T().Cleanup(daytona.Close)
	s.T().Cleanup(func() { close(release) })
	s.T().Setenv("DAYTONA_API_KEY", "key-1")
	s.T().Setenv("DAYTONA_API_URL", daytona.URL+"/api")
	settings := s.settings
	settings.Redis.Addr = address
	settings.CodeSandbox.SecretPrefix = prefix
	// The router runs its tasks in process, so no other router on this Redis can block its startup sweep.
	// Asynq keeps a task's uniqueness lock for 55 seconds when the task fails, as a sweep stopped half-way does.
	settings.Async.Backend = config.AsyncBackendInProcess

	stop := s.start(settings)
	select {
	case <-listing:
	case <-time.After(30 * time.Second):
		s.Require().Fail("the router did not list the secrets it left behind")
	}
	s.Require().NoError(stop())

	// The cancelled request ends at once; ten seconds is slack for a loaded machine.
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		s.Fail("the sweep went on after the router stopped")
	}
}

// The router starts the sweep that retires the status urls of old placed calls.
func (s *RouterStartSuite) TestAStartingRouterRetiresTheStatusURLsOfOldCalls() {
	previous := phoneSweepEvery
	// Well inside the wait below; the production ten minutes would outlast it.
	phoneSweepEvery = 50 * time.Millisecond
	s.T().Cleanup(func() { phoneSweepEvery = previous })
	// Past a status url's lifetime, phone.MaxCallLength and an hour (statusTokenLifetime in
	// internal/phone/service.go).
	placed := time.Now().UTC().Add(-phone.MaxCallLength - 2*time.Hour)
	call := store.CallLeg{
		Token: uuid.NewString(), CustomerID: "customer-" + uuid.NewString(), CallType: "default", CallID: uuid.NewString(),
		Vendor: "telnyx", Direction: store.Outbound, LocalNumber: "+15125550100", RemoteNumber: "+15125550199", Reports: true,
		PlacedAt: &placed,
	}
	s.Require().NoError(s.db.CallLegs.Place(s.ctx, &call))
	s.T().Cleanup(func() {
		_, err := s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM call_legs WHERE id = ?", call.ID)
		s.NoError(err)
	})
	retired := func() bool {
		var gone bool
		err := s.db.GlobalDB().QueryRowContext(s.ctx, "SELECT token_hash IS NULL FROM call_legs WHERE id = ?", call.ID).Scan(&gone)
		return err == nil && gone
	}

	stop := s.start(s.settings)

	s.Eventually(retired, 30*time.Second, 50*time.Millisecond, "the old call's status url is still live")
	s.Require().NoError(stop())
}

// The router's phone sweep deletes the bridges of calls nobody answered, and only those.
func (s *RouterStartSuite) TestAStartingRouterSweepsTheBridgesOfCallsNobodyAnswered() {
	previous := phoneSweepEvery
	// Well inside the wait below; the production ten minutes would outlast it.
	phoneSweepEvery = 50 * time.Millisecond
	s.T().Cleanup(func() { phoneSweepEvery = previous })
	customer := "customer-" + uuid.NewString()
	for _, expires := range []time.Time{time.Now().Add(-time.Minute), time.Now().Add(time.Hour)} {
		s.Require().NoError(s.db.CallBridges.Insert(s.ctx, &store.CallBridge{
			Token: uuid.NewString(), CustomerID: customer, Vendor: "plivo", TrunkURI: "sip:x@example.com",
			CallID: uuid.NewString(), ExpiresAt: expires,
		}))
	}
	s.T().Cleanup(func() {
		_, err := s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM call_bridges WHERE customer_id = ?", customer)
		s.NoError(err)
	})
	parked := func() int {
		var count int
		s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx,
			"SELECT count(*) FROM call_bridges WHERE customer_id = ?", customer).Scan(&count))
		return count
	}

	stop := s.start(s.settings)

	s.Eventually(func() bool { return parked() == 1 }, 30*time.Second, 50*time.Millisecond, "the expired bridge is still parked")
	s.Require().NoError(stop())
	var waiting bool
	s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx,
		"SELECT expires_at > now() FROM call_bridges WHERE customer_id = ?", customer).Scan(&waiting))
	s.True(waiting, "the bridge kept is the one still waiting for its fetch")
}

// The router starts the sweep that closes idle episodes where an agent config has the cards on.
func (s *RouterStartSuite) TestAStartingRouterClosesAnIdleEpisode() {
	customer := "customer-" + uuid.NewString()
	carded := &store.AgentConfig{CustomerID: customer, Name: "carded", EpisodeCards: store.AgentEpisodeCards{On: true}}
	s.Require().NoError(s.db.AgentConfigs.Insert(s.ctx, carded))
	s.T().Cleanup(func() { s.NoError(s.db.AgentConfigs.Delete(context.Background(), customer, carded.ID)) })
	contact := store.ContactMapEntry{
		CustomerID: customer, ConfigID: carded.ID, Kind: store.ContactSlack,
		Address: "T1:U1", ConversationID: "agent:omni-" + uuid.NewString(),
	}
	_, err := s.db.ContactMapEntries.Map(s.ctx, &contact)
	s.Require().NoError(err)
	episode := store.Episode{
		CustomerID: customer, ContactID: contact.ID, Source: store.EpisodeSlack, ThreadChannel: "agent:thread-" + uuid.NewString(),
		// Past episodes.idle_after, an hour by default (config.Defaults).
		StartedAt: time.Now().Add(-2 * time.Hour),
	}
	_, err = s.db.Episodes.Open(s.ctx, &episode)
	s.Require().NoError(err)
	s.T().Cleanup(func() {
		_, err := s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM episodes WHERE id = ?", episode.ID)
		s.NoError(err)
		_, err = s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM contact_map WHERE id = ?", contact.ID)
		s.NoError(err)
	})
	closed := func() bool {
		var status string
		err := s.db.GlobalDB().QueryRowContext(s.ctx, "SELECT status FROM episodes WHERE id = ?", episode.ID).Scan(&status)
		return err == nil && status != "in_progress"
	}

	stop := s.start(s.settings)

	s.Eventually(closed, 30*time.Second, 50*time.Millisecond, "the idle episode is still open")
	s.Require().NoError(stop())
}

// The router starts the sweep that ends the legs nothing said had ended, and the sweep ends
// when the router is told to stop.
func (s *RouterStartSuite) TestAStartingRouterEndsALegLeftRingingUntilItStops() {
	previous := legSweepEvery
	// Well inside the wait below; the production ten minutes would outlast it.
	legSweepEvery = 50 * time.Millisecond
	s.T().Cleanup(func() { legSweepEvery = previous })
	// A leg that rang past the longest a call may last, and whose phone never joined.
	stale := func() int64 {
		leg := store.CallLeg{
			CustomerID: "customer-" + uuid.NewString(), CallType: "default", CallID: uuid.NewString(),
			Vendor: "telnyx", Direction: store.Outbound, LocalNumber: "+15125550100", RemoteNumber: "+15125550199",
			DialedAt: time.Now().UTC().Add(-phone.MaxCallLength - time.Hour),
		}
		opened, err := s.db.CallLegs.Open(s.ctx, &leg)
		s.Require().NoError(err)
		s.Require().True(opened)
		s.T().Cleanup(func() {
			_, err := s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM call_legs WHERE id = ?", leg.ID)
			s.NoError(err)
		})
		return leg.ID
	}
	ended := func(id int64) func() bool {
		return func() bool {
			var reason string
			err := s.db.GlobalDB().QueryRowContext(s.ctx, "SELECT end_reason FROM call_legs WHERE id = ? AND ended_at IS NOT NULL", id).Scan(&reason)
			return err == nil && reason == store.LegUnanswered
		}
	}
	first := stale()

	stop := s.start(s.settings)

	s.Eventually(ended(first), 30*time.Second, 50*time.Millisecond, "the leg left ringing is still open")
	// A leg gone stale after the first sweep is ended by a later one: the sweep repeats.
	second := stale()
	s.Eventually(ended(second), 30*time.Second, 50*time.Millisecond, "a leg left ringing after the first sweep is still open")
	s.Require().NoError(stop())
}

// The router starts asking the 10DLC vendor where the campaigns it holds stand, for the reports
// its hook missed, and stops asking when the router is told to stop.
func (s *RouterStartSuite) TestAStartingRouterAsksTheVendorAfterItsCampaignsUntilItStops() {
	telnyx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		campaign, found := strings.CutPrefix(r.URL.Path, "/v2/10dlc/campaign/")
		if r.Method != http.MethodGet || !found || !strings.HasPrefix(campaign, "campaign-") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"campaignId": %q, "campaignStatus": "MNO_REJECTED"}`, campaign)
	}))
	s.T().Cleanup(telnyx.Close)
	previousEvery, previousTelnyx := dlcPollEvery, telnyxDLC
	// Well inside the wait below; the production fifteen minutes would outlast it.
	dlcPollEvery = 50 * time.Millisecond
	telnyxDLC = dlctelnyx.Options{APIKey: "key-1", BaseURL: telnyx.URL}
	s.T().Cleanup(func() { dlcPollEvery, telnyxDLC = previousEvery, previousTelnyx })
	pending := func() string {
		useCase := store.UseCase{
			CustomerID: "customer-" + uuid.NewString(), Name: "Support", Status: dlc.VendorPending,
			Vendor: "telnyx", VendorCampaignID: "campaign-" + uuid.NewString(),
		}
		s.Require().NoError(s.db.UseCases.Insert(s.ctx, &useCase))
		// Its review log goes with it (ON DELETE CASCADE).
		s.T().Cleanup(func() {
			_, err := s.db.GlobalDB().ExecContext(context.Background(), "DELETE FROM dlc_use_cases WHERE id = ?", useCase.ID)
			s.NoError(err)
		})
		return useCase.ID
	}
	refused := func(id string) func() bool {
		return func() bool {
			var status string
			err := s.db.GlobalDB().QueryRowContext(s.ctx, "SELECT status FROM dlc_use_cases WHERE id = ?", id).Scan(&status)
			return err == nil && status == dlc.VendorRejected
		}
	}
	first := pending()

	stop := s.start(s.settings)

	s.Eventually(refused(first), 30*time.Second, 50*time.Millisecond, "the campaign the vendor refused is still pending")
	// A campaign the vendor holds after the first poll is asked after by a later one: the poll repeats.
	second := pending()
	s.Eventually(refused(second), 30*time.Second, 50*time.Millisecond, "a campaign pending after the first poll was never asked after")
	s.Require().NoError(stop())
}

// A router handed a listening socket (listen_fd) serves its API on it, not on listen address,
// and a router taking over for an old one, which is what a handed socket means, waits for the
// sandbox proxy address the old router still holds and serves the proxy there once it lets go.
func (s *RouterStartSuite) TestARouterHandedASocketServesOnItAndWaitsForTheProxyAddressTheOldRouterHolds() {
	settings := s.proxySettings()
	// The address a router that ignored the socket would take instead: not the socket's.
	settings.Addr = "127.0.0.1:0"
	public, fd := s.handedSocket()
	settings.ListenFD = fd
	old := s.heldAddress()
	settings.CodeSandbox.ProxyAddr = old.Addr().String()

	stop := s.start(settings)

	s.Eventually(func() bool { return healthy(public) }, 10*time.Second, 50*time.Millisecond,
		"nothing answered on the socket the router was handed")
	// The old router lets go of the proxy address, as a draining router does through
	// handOverProxy.
	s.Require().NoError(old.Close())
	s.Eventually(func() bool { return servesProxy(settings.CodeSandbox.ProxyAddr) }, 10*time.Second, 50*time.Millisecond,
		"the router handed a socket did not take the proxy address the old router let go of")
	s.Require().NoError(stop())
}

// Defect (AI-2895): run decides the overlap from something other than a handed socket, so a
// plain rollout stops serving metrics when its drain starts, or an overlap deploy keeps the
// address the router taking over waits for. Nothing is held, so the drain ends as it starts.
func (s *RouterStartSuite) TestADrainingRouterHandsItsMetricsOverOnlyWhenHandedASocket() {
	for _, handed := range []bool{false, true} {
		s.Run(fmt.Sprintf("handed a socket: %v", handed), func() {
			settings := s.settings
			settings.MetricsAddr = freeAddress(s.T())
			settings.Shutdown.Drain = time.Minute
			if handed {
				_, settings.ListenFD = s.handedSocket()
			}

			stop, logs := s.startLogged(settings)
			stopping := time.Now()
			s.Require().NoError(stop())

			// On base a router holding no session stopped here in under 100 ms, so 10 s leaves room
			// for a loaded machine. A router that lingers for metricsLinger (60 s) fails earlier, when the
			// stop helper's 30 s wait ends.
			s.Less(time.Since(stopping), 10*time.Second, "the router lingered though its metrics address is not its own")
			s.Equal(handed, slices.Contains(logs.said(), "stopped serving metrics for the router taking over"))
			s.False(servesMetrics(settings.MetricsAddr), "metrics outlived the router")
		})
	}
}

// Defect: a router told its metrics address is its own hands it over at its drain, or exits
// the moment its last session ends, so a scrape never reads what its drain counted.
func (s *RouterStartSuite) TestADrainingRouterWhoseMetricsAddressIsItsOwnServesItUntilItExits() {
	settings := s.settings
	settings.MetricsAddr = freeAddress(s.T())
	settings.MetricsOwn = true
	settings.Shutdown.Drain = time.Minute
	_, settings.ListenFD = s.handedSocket()

	stop, logs := s.startLogged(settings)
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	s.Require().Eventually(func() bool {
		return slices.Contains(logs.said(), "sessions ended, serving metrics a while longer before exiting")
	},
		10*time.Second, 10*time.Millisecond, "the router did not linger after its drain")
	s.True(servesMetrics(settings.MetricsAddr), "metrics stopped being served before the router exited")
	s.NotContains(logs.said(), "stopped serving metrics for the router taking over")

	s.Require().NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
	s.Require().NoError(<-stopped)
	s.False(servesMetrics(settings.MetricsAddr), "metrics outlived the router")
}

// Defect: a router whose metrics address is its own stops serving them before sessions.Shutdown
// has ended the sessions its drain left, so no scrape reads those ends.
func (s *RouterStartSuite) TestARouterWhoseMetricsAddressIsItsOwnServesTheEndsOfTheSessionsItsDrainLeft() {
	settings := s.settings
	settings.MetricsOwn = true
	stop, logs, metrics, before := s.holdingASession(settings, "customer-"+uuid.NewString())

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	s.Require().Eventually(func() bool {
		return slices.Contains(logs.said(), "sessions ended, serving metrics a while longer before exiting")
	}, 20*time.Second, 10*time.Millisecond, "the router did not linger after its drain ran out")
	s.Contains(logs.said(), "the drain ran out, ending the sessions still running")
	after, served := shutdownEnds(scrape(metrics))
	s.True(served, "metrics stopped before the router exited")
	s.Equal(before+1, after, "the session the drain left was not counted on /metrics")

	s.Require().NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
	s.Require().NoError(<-stopped)
}

// Defect: a router whose metrics address is its own lingers before its last writes (the usage
// writer's drain, the activity record, the alert loops' last check), so they wait out the
// linger, a kill during it loses what was still queued, and what they count is never scraped.
func (s *RouterStartSuite) TestARouterWhoseMetricsAddressIsItsOwnLingersAfterItsLastWrites() {
	settings := s.settings
	settings.MetricsOwn = true
	customer := "customer-" + uuid.NewString()
	stop, logs, _, _ := s.holdingASession(settings, customer)
	// The activity record writes the session's request only when it closes: its minute has not
	// passed. The hook runs while the linger is logged, before the linger waits.
	var lingered atomic.Bool
	var written atomic.Int64
	var read atomic.Pointer[error]
	logs.when("sessions ended, serving metrics a while longer before exiting", func() {
		requests, err := s.activity(customer)
		written.Store(requests)
		read.Store(&err)
		lingered.Store(true)
	})

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	s.Require().Eventually(lingered.Load, 20*time.Second, 10*time.Millisecond, "the router did not linger after its drain ran out")
	s.Require().NoError(*read.Load())
	s.Equal(int64(1), written.Load(), "the router lingered before its activity record wrote the session's request")

	s.Require().NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
	s.Require().NoError(<-stopped)
}

// Defect: a router with no drain whose metrics address is its own lingers at every stop,
// past what its supervisor waits for it.
func (s *RouterStartSuite) TestARouterWhoseMetricsAddressIsItsOwnDoesNotLingerWithoutADrain() {
	settings := s.settings
	settings.MetricsAddr = freeAddress(s.T())
	settings.MetricsOwn = true
	settings.Shutdown.Drain = 0

	stop, logs := s.startLogged(settings)
	stopping := time.Now()
	s.Require().NoError(stop())
	// A router with no drain holding no session stops in under a second, so 10 s leaves room for
	// a loaded machine. A router that lingers for metricsLinger (60 s) fails earlier, when the stop
	// helper's 30 s wait ends.
	s.Less(time.Since(stopping), 10*time.Second, "the router lingered without a drain")
	s.NotContains(logs.said(), "sessions ended, serving metrics a while longer before exiting")
	s.False(servesMetrics(settings.MetricsAddr), "metrics outlived the router")
}

// The control: a router whose metrics address is not its own ends the session its drain left
// and exits without a linger, its metrics stopped, as on base.
func (s *RouterStartSuite) TestARouterWhoseMetricsAddressIsNotItsOwnExitsOnceItsDrainRunsOut() {
	stop, logs, metrics, _ := s.holdingASession(s.settings, "customer-"+uuid.NewString())
	// The activity record's write at exit comes after sessions.Shutdown and the usage writer's
	// drain. Held on a lock here, it shows /metrics already closed then, as on base, where it
	// closes before sessions.Shutdown.
	lock, err := s.db.GlobalDB().BeginTx(s.ctx, nil)
	s.Require().NoError(err)
	defer func() { _ = lock.Rollback() }()
	_, err = lock.ExecContext(s.ctx, "LOCK TABLE customer_activity IN EXCLUSIVE MODE")
	s.Require().NoError(err)

	stopping := time.Now()
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	s.Require().Eventually(s.activityWaits, 10*time.Second, 10*time.Millisecond, "the router never wrote its activity record")
	s.False(servesMetrics(metrics), "metrics were still served at the router's last writes")
	s.Require().NoError(lock.Rollback())
	s.Require().NoError(<-stopped)
	// The drain below is 1 s; 10 s leaves room for a loaded machine. A router that lingers for
	// metricsLinger (60 s) fails earlier, when the stop helper's 30 s wait ends.
	s.Less(time.Since(stopping), 10*time.Second, "the router lingered though its metrics address is not its own")
	s.Contains(logs.said(), "the drain ran out, ending the sessions still running")
	s.NotContains(logs.said(), "sessions ended, serving metrics a while longer before exiting")
	s.False(servesMetrics(metrics), "metrics outlived the router")
}

// activity is how many requests the activity record wrote for customer. It does not check the
// error itself, so a hook on the router's goroutine can call it.
func (s *RouterStartSuite) activity(customer string) (int64, error) {
	var requests int64
	err := s.db.GlobalDB().QueryRowContext(s.ctx,
		"SELECT COALESCE(sum(requests), 0) FROM customer_activity WHERE app_id = ?", customer).Scan(&requests)
	return requests, err
}

// activityWaits reports whether a write to customer_activity waits on a lock.
func (s *RouterStartSuite) activityWaits() bool {
	var waiting int
	s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx,
		"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%customer_activity%'").Scan(&waiting))
	return waiting > 0
}

// holdingASession starts a router that holds a written session of customer, with a drain that
// runs out with it still held, and gives the count of shutdown session ends its metrics served
// before.
func (s *RouterStartSuite) holdingASession(settings config.Config, customer string) (stop func() error, logs *listenLog, metrics string, before float64) {
	settings.Addr = freeAddress(s.T())
	settings.MetricsAddr = freeAddress(s.T())
	// The mock language model holds a written session without a provider key, and an incognito
	// one needs no Stream Chat channel.
	settings.MockProviders = true
	// Runs out with the session still held: nothing here ends it.
	settings.Shutdown.Drain = time.Second
	stop, logs = s.startLogged(settings)
	s.Require().Eventually(func() bool {
		var served bool
		before, served = shutdownEnds(scrape(settings.MetricsAddr))
		return served
	}, 10*time.Second, 10*time.Millisecond, "the router never served its session ends")

	request, err := http.NewRequest(http.MethodPost, "http://"+settings.Addr+"/v1/agents/sessions",
		strings.NewReader(`{"llm": "mock/mock-llm", "incognito": true}`))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+s.noauthToken(customer))
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	body, _ := io.ReadAll(response.Body)
	s.Require().NoError(response.Body.Close())
	s.Require().Equal(http.StatusCreated, response.StatusCode, string(body))
	return stop, logs, settings.MetricsAddr, before
}

// shutdownEnds is the count of sessions ended by a router's shutdown in what its /metrics served,
// and whether the series was there.
func shutdownEnds(served string) (float64, bool) {
	for line := range strings.Lines(served) {
		if !strings.HasPrefix(line, "router_session_ends_total{") || !strings.Contains(line, `reason="shutdown"`) {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(line[strings.LastIndex(line, " ")+1:]), 64)
		return value, err == nil
	}
	return 0, false
}

// The control: a router handed no socket takes its listen address, and an address the proxy
// wants that another process holds fails its start, as on base, where a held address always
// did. Only a router handed a socket waits for it.
func (s *RouterStartSuite) TestARouterHandedNoSocketFailsOnAProxyAddressAnotherProcessHolds() {
	settings := s.proxySettings()
	s.Require().Zero(settings.ListenFD, "listen_fd is off unless it is set")
	settings.Addr = "127.0.0.1:0"
	held := s.heldAddress()
	settings.CodeSandbox.ProxyAddr = held.Addr().String()

	stopped := make(chan struct{})
	var runErr error
	go func() {
		runErr = run(settings, slog.New(slog.DiscardHandler))
		close(stopped)
	}()
	select {
	case <-stopped:
		s.Require().EqualError(runErr, "listen tcp "+held.Addr().String()+": bind: address already in use")
	case <-time.After(15 * time.Second):
		s.NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
		<-stopped
		s.Require().Fail("the router waited for a proxy address it was not handed a socket to take over")
	}
}

// The router run builds from its settings hands TWILIO_WEBHOOK_AUTH_TOKEN and ROUTER_PUBLIC_URL to
// the Twilio events route; an unwired token leaves the route answering 404 to every alert.
func (s *RouterStartSuite) TestAStartingRouterAcceptsAnAlertSignedWithTheTwilioToken() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.PublicURL = "https://router.example.test"
	settings.Twilio.WebhookAuthToken = rand.Text()
	s.start(settings)

	form := url.Values{"Sid": {"NO" + rand.Text()}, "Payload": {`{"error_code":"10001"}`}}
	signature := twiliosig.Sign(settings.Twilio.WebhookAuthToken, settings.PublicURL+"/v1/phone/hooks/twilio/events", form)

	s.Equal(http.StatusNoContent, s.postTwilioAlert(settings.Addr, form, signature))
	other := twiliosig.Sign(rand.Text(), settings.PublicURL+"/v1/phone/hooks/twilio/events", form)
	s.Equal(http.StatusUnauthorized, s.postTwilioAlert(settings.Addr, form, other), "a signature of another token")
}

// A router without a token answers 400 not_configured. This test finds a wiring fault. A route
// that always answers 204 does not pass it.
func (s *RouterStartSuite) TestAStartingRouterWithNoTwilioTokenHasNoTwilioEventsRoute() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.PublicURL = "https://router.example.test"
	s.start(settings)

	form := url.Values{"Sid": {"NO" + rand.Text()}, "Payload": {`{"error_code":"10001"}`}}
	signature := twiliosig.Sign("any-token", settings.PublicURL+"/v1/phone/hooks/twilio/events", form)

	s.Equal(http.StatusBadRequest, s.postTwilioAlert(settings.Addr, form, signature))
}

// The router run builds from its settings hands TWILIO_ACCOUNT_SID to the Twilio call route; unwired,
// every call Twilio signs for the account is hung up as naming another.
func (s *RouterStartSuite) TestAStartingRouterTakesATwilioCallOnItsOwnAccount() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.PublicURL = "https://router.example.test"
	settings.Twilio.WebhookAuthToken = rand.Text()
	settings.Twilio.AccountSID = "AC" + strings.Repeat("0", 31) + "1"
	stop, logs := s.startLogged(settings)

	form := url.Values{"AccountSid": {settings.Twilio.AccountSID}, "Direction": {"inbound"}, "To": {"+15125550100"}}
	signature := twiliosig.Sign(settings.Twilio.WebhookAuthToken, settings.PublicURL+"/v1/phone/hooks/twilio", form)
	request, err := http.NewRequest(http.MethodPost, "http://"+settings.Addr+"/v1/phone/hooks/twilio",
		strings.NewReader(form.Encode()))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set(twiliosig.SignatureHeader, signature)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Require().NoError(stop())

	s.Equal(http.StatusOK, response.StatusCode)
	var hungUp []string
	for _, warning := range logs.warned() {
		if strings.HasPrefix(warning, "hung up a twilio call") {
			hungUp = append(hungUp, warning)
		}
	}
	s.Require().Len(hungUp, 1, "warnings: %q", logs.warned())
	s.NotContains(hungUp[0], "TWILIO_ACCOUNT_SID", "the call names the router's own account")
}

func (s *RouterStartSuite) postTwilioAlert(address string, form url.Values, signature string) int {
	request, err := http.NewRequest(http.MethodPost, "http://"+address+"/v1/phone/hooks/twilio/events",
		strings.NewReader(form.Encode()))
	s.Require().NoError(err)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set(twiliosig.SignatureHeader, signature)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	return response.StatusCode
}

// proxySettings is a router that serves the sandbox egress proxy: it needs redis, connectors
// and so a keyring.
func (s *RouterStartSuite) proxySettings() config.Config {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	settings := s.settings
	settings.Redis.Addr = address
	setDevKEK(s.T(), "listen-fd-key")
	settings.Connectors.Enabled = true
	settings.CodeSandbox.ProxyCACert, settings.CodeSandbox.ProxyCAKey = newCA(s.T())
	return settings
}

// handedSocket is a listening socket as a supervisor holds one for the routers it starts, and
// the descriptor of its copy handed to a router, which closes that copy when it is done with it.
// The supervisor's own stays open, so the socket keeps listening after the router.
func (s *RouterStartSuite) handedSocket() (address string, fd int) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.Require().NoError(err)
	file, err := listener.(*net.TCPListener).File()
	s.Require().NoError(err)
	address = listener.Addr().String()
	s.Require().NoError(listener.Close())
	s.T().Cleanup(func() { _ = file.Close() })
	fd, err = syscall.Dup(int(file.Fd()))
	s.Require().NoError(err)
	return address, fd
}

// heldAddress is a loopback address another process holds, on a port below the ephemeral ranges
// of Linux (32768-60999) and macOS (49152-65535), so nothing else takes it once it is let go.
func (s *RouterStartSuite) heldAddress() net.Listener {
	for range 100 {
		offset, err := rand.Int(rand.Reader, big.NewInt(12768))
		s.Require().NoError(err)
		holder, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 20000+offset.Int64()))
		if err == nil {
			s.T().Cleanup(func() { _ = holder.Close() })
			return holder
		}
	}
	s.Require().FailNow("no free port between 20000 and 32767")
	return nil
}

// healthy is whether the router's API answers on address.
func healthy(address string) bool {
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Get("http://" + address + "/health")
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// start runs the router as its serve command does, and waits for its public listener: a stop
// signal before that fails the start with the context's error. stop sends it the signal a
// deployment sends and gives what run returned. A failed wait ends the test with the router
// still up; run has a handler for SIGTERM only while it runs, so the cleanup stops it here and
// not by the signal killing the binary.
func (s *RouterStartSuite) start(settings config.Config) (stop func() error) {
	stop, _ = s.startLogged(settings)
	return stop
}

// startLogged is start that also gives what the router logged.
func (s *RouterStartSuite) startLogged(settings config.Config) (stop func() error, logs *listenLog) {
	stopped := make(chan struct{})
	logs = &listenLog{listening: make(chan struct{})}
	var runErr error
	go func() {
		runErr = run(settings, slog.New(logs))
		close(stopped)
	}()
	stop = sync.OnceValue(func() error {
		select {
		case <-stopped:
			return fmt.Errorf("the router stopped before it was told to: %v", runErr)
		default:
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			return err
		}
		select {
		case <-stopped:
			return runErr
		case <-time.After(30 * time.Second):
			return errors.New("the router did not stop on SIGTERM")
		}
	})
	s.T().Cleanup(func() { s.NoError(stop()) })
	select {
	case <-logs.listening:
	case <-stopped:
		s.Require().Failf("the router stopped as it started", "error: %v", runErr)
	// The 30 s the start test has always waited; a start here takes under a second.
	case <-time.After(30 * time.Second):
		s.Require().Fail("the router did not start listening")
	}
	return stop, logs
}

// Defect: the router built without its activity record (the server counts nothing), or without
// closing it (what the last minute counted is lost when it stops). The interval is a minute, so
// the row can only be there because the stop wrote it.
func (s *RouterStartSuite) TestARunningRouterCountsAnAppsRequestAndWritesItWhenItStops() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	customer := "customer-" + uuid.NewString()
	stop := s.start(settings)

	request, err := http.NewRequest(http.MethodGet, "http://"+settings.Addr+"/v1/agents/skills", nil)
	s.Require().NoError(err)
	request.Header.Set("Authorization", "Bearer "+s.noauthToken(customer))
	request.Header.Set("X-Stream-Client", store.AuditSourceCLI)
	response, err := http.DefaultClient.Do(request)
	s.Require().NoError(err)
	s.Require().NoError(response.Body.Close())
	s.Require().Less(response.StatusCode, http.StatusInternalServerError)
	s.Require().NoError(stop())

	var requests int64
	s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx,
		"SELECT COALESCE(sum(requests), 0) FROM customer_activity WHERE app_id = ? AND area = 'dashboard_reads' AND client = ?",
		customer, store.AuditSourceCLI).Scan(&requests))
	s.Equal(int64(1), requests)
}

// Defect: the router built without all management keys in rotation, so a job holding either
// the current or previous key is refused. A call with no token is the control.
func (s *RouterStartSuite) TestAStartingRouterTakesBothManageKeys() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	currentKey, previousKey := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	settings.Auth.ManageKeys = "k2:" + currentKey + ",k1:" + previousKey
	s.start(settings)
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	tokCurrent, err := auth.SignManageToken("k2", currentKey, auth.ManageClaims{
		Scope: auth.ScopeActivityRead, ActorID: "job-1", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
	})
	s.Require().NoError(err)
	tokPrevious, err := auth.SignManageToken("k1", previousKey, auth.ManageClaims{
		Scope: auth.ScopeActivityRead, ActorID: "job-1", IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
	})
	s.Require().NoError(err)
	for name, tc := range map[string]struct {
		token  string
		status int
	}{
		"current":  {tokCurrent, http.StatusOK},
		"previous": {tokPrevious, http.StatusOK},
		"none":     {"", http.StatusUnauthorized},
	} {
		request, err := http.NewRequest(http.MethodGet, "http://"+settings.Addr+"/v1/manage/activity?from="+day+"&to="+day, nil)
		s.Require().NoError(err)
		if tc.token != "" {
			request.Header.Set("Authorization", "Bearer "+tc.token)
		}
		response, err := http.DefaultClient.Do(request)
		s.Require().NoError(err)
		s.Require().NoError(response.Body.Close())
		s.Equal(tc.status, response.StatusCode, name)
	}
}

// Defect: the router builds the trunk call provider but never starts it, so no node it stops
// beside hands it calls, and a drain started with this one's claims unrenewed.
func (s *RouterStartSuite) TestARunningRouterSaysItTakesTrunkCallsOverUntilItStops() {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	client, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(client.Close)
	// Another router on this Redis may be one already.
	before := s.takingTrunkCalls(client)
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.Redis.Addr = address
	setDevKEK(s.T(), "trunk-key")

	stop := s.start(settings)

	var node string
	s.Require().Eventually(func() bool {
		node = joined(before, s.takingTrunkCalls(client))
		return node != ""
	}, 10*time.Second, 20*time.Millisecond, "the running router does not say it takes trunk calls over")
	s.Require().NoError(stop())
	s.NotContains(s.takingTrunkCalls(client), node, "the stopped router still says it takes trunk calls over")
}

// Defect: the router serves without agreeing on the shard list, so one missing a shard
// writes calls where the others never read.
func (s *RouterStartSuite) TestARouterKnowingOtherShardsThanTheRunningOnesRefusesToStart() {
	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	client, err := redisready.NewClient(rueidis.ClientOption{InitAddress: []string{address}, DisableCache: true})
	s.Require().NoError(err)
	s.T().Cleanup(client.Close)
	s.Require().NoError(client.Do(s.ctx, client.B().Set().Key(node.ShardsKey).Value("us-east4,us-west1").Ex(time.Minute).Build()).Error())
	s.T().Cleanup(func() { s.NoError(client.Do(s.ctx, client.B().Del().Key(node.ShardsKey).Build()).Error()) })
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.Redis.Addr = address

	stopped := make(chan struct{})
	var runErr error
	go func() {
		runErr = run(settings, slog.New(slog.DiscardHandler))
		close(stopped)
	}()
	select {
	case <-stopped:
		s.ErrorIs(runErr, node.ErrShardsDisagree)
	case <-time.After(15 * time.Second):
		s.NoError(syscall.Kill(os.Getpid(), syscall.SIGTERM))
		<-stopped
		s.Fail("the router started with another shard list than the running routers'")
	}
}

// takingTrunkCalls is every node that says now that it takes trunk calls over.
func (s *RouterStartSuite) takingTrunkCalls(client rueidis.Client) []string {
	nodes, err := trunkCallTakers(s.ctx, client)
	s.Require().NoError(err)
	return nodes
}

func trunkCallTakers(ctx context.Context, client rueidis.Client) ([]string, error) {
	return client.Do(ctx, client.B().Zrangebyscore().Key("{siptrunk}:nodes").
		Min("("+strconv.FormatInt(time.Now().UnixMilli(), 10)).Max("+inf").Build()).AsStrSlice()
}

// joined is a node in now that is not in before, or "" when there is none.
func joined(before, now []string) string {
	for _, n := range now {
		if !slices.Contains(before, n) {
			return n
		}
	}
	return ""
}

// listenLog drops the router's logs and tells when it logs that it is listening.
type listenLog struct {
	listening chan struct{}
	once      sync.Once
	mu        sync.Mutex
	warnings  []string
	messages  []string
	hooks     map[string]func()
}

// when calls hook each time the router logs message, on the goroutine that logs it, so the hook
// sees the router as it is at that line.
func (l *listenLog) when(message string, hook func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hooks == nil {
		l.hooks = map[string]func(){}
	}
	l.hooks[message] = hook
}

// said is every message logged so far, at any level.
func (l *listenLog) said() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.messages)
}

// warned is every warning logged so far.
func (l *listenLog) warned() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.warnings)
}

func (l *listenLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *listenLog) Handle(_ context.Context, record slog.Record) error {
	l.mu.Lock()
	if record.Level == slog.LevelWarn {
		l.warnings = append(l.warnings, record.Message)
	}
	l.messages = append(l.messages, record.Message)
	hook := l.hooks[record.Message]
	l.mu.Unlock()
	if hook != nil {
		hook()
	}
	if record.Message == "listening" {
		l.once.Do(func() { close(l.listening) })
	}
	return nil
}

func (l *listenLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *listenLog) WithGroup(string) slog.Handler      { return l }

// Defect: the router builds the cost anomaly check but never starts it, or builds it with no
// store, or stops without giving its lock back. A started check holds the lock until it stops.
func (s *RouterStartSuite) TestARouterWithASlackChannelChecksCostAnomaliesUntilItStops() {
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.Limits.SlackToken, settings.Limits.SlackChannel = "xoxb-test", "C0TEST"
	stop := s.start(settings)
	// The lock is taken by the check's first pass; 10 s is far above the under-a-second start.
	s.awaitCostAnomalyLock(10 * time.Second)
	s.Require().NoError(stop())
	other := s.db.CostAnomalyLock()
	defer other.Release()
	held, err := other.Hold(s.ctx)
	s.Require().NoError(err)
	s.True(held, "the router kept the lock after it stopped")
}

// awaitCostAnomalyLock polls on the test goroutine until a session holds the cost anomaly lock
// (store.CostAnomalyLock), so a failed query fails the test with its own error. It reads pg_locks, since a probe
// that tried the lock before the router's first check would take it and keep it.
func (s *RouterStartSuite) awaitCostAnomalyLock(wait time.Duration) {
	deadline := time.Now().Add(wait)
	for {
		var held bool
		s.Require().NoError(s.db.GlobalDB().QueryRowContext(s.ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
WHERE locktype = 'advisory' AND granted AND objsubid = 1
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND ((classid::bigint << 32) | objid::bigint) = (?)::bigint)`, store.AdvisoryLockKey(0, "router.cost_anomaly")).Scan(&held))
		if held {
			return
		}
		s.Require().True(time.Now().Before(deadline), "the router does not hold the cost anomaly lock")
		time.Sleep(20 * time.Millisecond)
	}
}

// This test catches the router building its permission check from the mode alone, so that apps in
// ROUTER_PERMISSIONS_ENFORCE_APPS run in shadow like every other app.
func (s *RouterStartSuite) TestARouterStartedInShadowRefusesTheGuestsOfTheAppsInEnforce() {
	listed, other := "customer-"+uuid.NewString(), "customer-"+uuid.NewString()
	settings := s.settings
	settings.Addr = freeAddress(s.T())
	settings.Permissions = config.Permissions{Mode: config.PermissionsShadow, EnforceApps: []string{listed}}
	s.start(settings)
	search := func(customer string) (int, string) {
		token, err := auth.UnsignedToken(auth.TokenClaims{
			Kind: auth.KindGuest, UserID: "guest-1", AppID: customer, OrganizationID: "org-" + customer,
		})
		s.Require().NoError(err)
		request, err := http.NewRequest(http.MethodPost, "http://"+settings.Addr+"/v1/search",
			strings.NewReader(`{"query":"anything"}`))
		s.Require().NoError(err)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		s.Require().NoError(err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		s.Require().NoError(err)
		return response.StatusCode, string(body)
	}

	status, body := search(listed)
	s.Equal(http.StatusForbidden, status, body)
	s.Contains(body, `"code":"permission_denied"`)
	status, body = search(other)
	s.NotEqual(http.StatusForbidden, status, "an app not in the list is refused: %s", body)
}

// Defect: the warning of a router with no keyring names a variable the router no longer
// reads, and sends an operator to set it.
func (s *RouterStartSuite) TestARouterWithNoKeyringWarnsWhichVariablesToSet() {
	for _, name := range []string{"ROUTER_DEV_KEK", "ROUTER_AUTH_KEK", "ROUTER_AUTH_KEK_V1", "ROUTER_AUTH_KEK_V1_WRAPPED"} {
		s.T().Setenv(name, "")
	}
	settings := s.settings
	settings.Addr = freeAddress(s.T())

	stop, logs := s.startLogged(settings)
	s.Require().NoError(stop())

	var found string
	for _, warning := range logs.warned() {
		if strings.HasPrefix(warning, "no key encryption keyring set") {
			found = warning
		}
	}
	s.Require().NotEmpty(found, "warnings: %q", logs.warned())
	s.Contains(found, "(ROUTER_DEV_KEK (local), or ROUTER_AUTH_KEK_V1_WRAPPED with ROUTER_AUTH_KMS_KEY (hosted))")
}
