//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
)

type ServerSuite struct {
	RouterSuite

	// base is the hour every statistic in this suite falls in. A fixed hour keeps the
	// windows a test asks for readable, and the app is new in every test, so nothing else
	// is counted in it.
	base time.Time
}

func TestServerSuite(t *testing.T) {
	runSuite(t, new(ServerSuite))
}

// insertRequest writes one request as the writer does, through InsertMany, giving it a usage
// id when it has none, and leaves on request what the write set.
func insertRequest(ctx context.Context, db *store.Store, request *store.Request) error {
	if request.UsageID == uuid.Nil {
		request.UsageID = uuid.Must(uuid.NewV7())
	}
	rows := []store.Request{*request}
	_, err := db.Requests.InsertMany(ctx, rows)
	*request = rows[0]
	return err
}

// SetupSuite records a request for the model this deployment routes to, so that whenever
// this suite first counts popularity, there is something for the model to have a share of.
func (s *ServerSuite) SetupSuite() {
	s.RouterSuite.SetupSuite()
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality: "stt", CustomerID: s.utils.uuid(),
		Provider: "stub", Model: "stub-model",
		StartedAt: time.Now(), Success: true,
	}))
}

// SetupTest gives every test an app of its own, because a statistic is everything one
// customer spent.
func (s *ServerSuite) SetupTest() {
	s.useApp(s.data.createApp())
	s.base = time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
}

func (s *ServerSuite) TestHealthReportsEveryDependencyAsOk() {
	var status HealthStatus
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, "/health", nil, &status))

	s.Equal(Ok, status.Status)
	s.Equal("ok", status.Dependencies["postgres"])
	s.Equal("ok", status.Dependencies["redis"])
	s.Equal("ok", status.Dependencies["stt"])
	s.Equal("ok", status.Dependencies["tts"])
}

// The health check needs no credential, so what it says of a dependency must not name where
// the dependency is.
func (s *ServerSuite) TestHealthSaysADatabaseThatDoesNotAnswerIsUnavailableAndNothingMore() {
	url := s.unreachableDatabase(slog.New(slog.DiscardHandler))

	response, err := http.Get(url + "/health")
	s.Require().NoError(err)
	defer response.Body.Close()
	var status HealthStatus
	s.Require().NoError(json.NewDecoder(response.Body).Decode(&status))

	s.Equal(http.StatusServiceUnavailable, response.StatusCode)
	s.Equal("unavailable", status.Dependencies["postgres"])
}

// Every probe asks, so a database that is down would otherwise fill the log with one line each.
func (s *ServerSuite) TestADatabaseThatDoesNotAnswerTheHealthCheckIsLoggedOnceAMinute() {
	var logged bytes.Buffer
	url := s.unreachableDatabase(slog.New(slog.NewTextHandler(&logged, nil)))

	for range 2 {
		response, err := http.Get(url + "/health")
		s.Require().NoError(err)
		s.Require().NoError(response.Body.Close())
		s.Require().Equal(http.StatusServiceUnavailable, response.StatusCode)
	}

	s.Equal(1, strings.Count(logged.String(), "the database did not answer the health check"))
}

// unreachableDatabase serves a router whose database never answers, and returns its URL.
func (s *ServerSuite) unreachableDatabase(logger *slog.Logger) string {
	unreachable, err := store.Open("postgres://router:secret@127.0.0.1:1/router?sslmode=disable")
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(unreachable.Close()) })
	server, err := NewServer(Options{
		Permissions: testPermissions,
		Routers:     map[routing.Modality]routing.Inspector{routing.LLM: idleInspector{}},
		Store:       unreachable, Logger: logger,
	})
	s.Require().NoError(err)
	listener := httptest.NewServer(server.Handler())
	s.T().Cleanup(listener.Close)
	return listener.URL
}

func (s *ServerSuite) TestAnAnswerSaysHowLongTheServerTook() {
	round, response, body := s.timed(http.MethodGet, "/health")
	s.Require().Equal(http.StatusOK, response.StatusCode)

	// The point of reporting it: what the server spent is a part of what the caller
	// waited, and the difference is the network.
	spent := s.durationOf(body)
	s.Positive(spent)
	s.Less(spent, round.Seconds()*1000)
	s.InDelta(spent, s.stampOf(response), 1, "the header and the body disagree")
}

func (s *ServerSuite) TestARefusalSaysHowLongItTookToRefuse() {
	_, response, body := s.timed(http.MethodGet, "/v1/agents/sessions/"+s.utils.uuid())
	s.Require().Equal(http.StatusNotFound, response.StatusCode)

	s.Positive(s.durationOf(body))
	s.Positive(s.stampOf(response))
}

func (s *ServerSuite) TestAnAnswerThatIsNotOneDocumentIsOnlyStamped() {
	// The export is the one answer of this kind, and a router with shards refuses to give it.
	if s.store.Sharded() {
		s.T().Skip("a router with shards refuses to be a move's source")
	}

	_, response, body := s.timed(http.MethodGet, "/v1/data/export")
	s.Require().Equal(http.StatusOK, response.StatusCode)

	// A record per line has nowhere to name a duration, so it is left as it was and the
	// header carries the whole of the answer.
	s.Positive(s.stampOf(response))
	s.NotContains(string(body), `"duration"`)
}

// timed makes one request and reports how long the caller waited for it, alongside the
// answer.
func (s *ServerSuite) timed(method, path string) (time.Duration, *http.Response, []byte) {
	request, err := http.NewRequest(method, s.serverClient.requestURL(s.server.URL, path), nil)
	s.Require().NoError(err)
	request.Header = s.serverClient.header.Clone()

	started := time.Now()
	response, err := s.server.Client().Do(request)
	s.Require().NoError(err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	s.Require().NoError(err)
	return time.Since(started), response, body
}

// durationOf is the milliseconds a JSON answer says the server spent.
func (s *ServerSuite) durationOf(body []byte) float64 {
	var answered struct {
		Duration string `json:"duration"`
	}
	s.Require().NoError(json.Unmarshal(body, &answered), string(body))
	s.Require().NotEmpty(answered.Duration, "no duration in %s", string(body))

	spent, err := time.ParseDuration(answered.Duration)
	s.Require().NoError(err)
	return float64(spent) / float64(time.Millisecond)
}

// stampOf is the milliseconds the Server-Timing header reports.
func (s *ServerSuite) stampOf(response *http.Response) float64 {
	stamp := response.Header.Get("Server-Timing")
	s.Require().NotEmpty(stamp)

	var spent float64
	_, err := fmt.Sscanf(stamp, "app;dur=%f", &spent)
	s.Require().NoError(err, stamp)
	return spent
}

func (s *ServerSuite) TestRollupThenStatsReportsTheCustomersUsage() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 120, true)
	s.recordTurn(s.base.Add(6*time.Minute), 2000, 240, true)
	s.recordTurn(s.base.Add(7*time.Minute), 1000, 360, false)

	var rollup RollupResult
	s.Require().Equal(http.StatusOK, s.ops().do(http.MethodPost, "/v1/manage/stats/rollup",
		map[string]any{"granularity": "hourly", "from": s.from(), "to": s.to(time.Hour)}, &rollup))
	s.Equal(GranularityHourly, rollup.Granularity)
	s.Positive(rollup.BucketsWritten)

	buckets := s.stats("stt", "granularity=hourly", time.Hour)
	s.Require().Len(buckets, 1)

	bucket := buckets[0]
	s.Equal("stub", bucket.Provider)
	s.Equal("stub-model", bucket.Model)
	s.EqualValues(6000, bucket.AudioMsTotal, "audio duration is what providers bill for")
	s.EqualValues(3, bucket.RequestCount)
	s.EqualValues(1, bucket.ErrorCount)
	s.Require().NotNil(bucket.LatencyP50Ms)
	s.InDelta(240.0, *bucket.LatencyP50Ms, 0.001)
	s.Require().NotNil(bucket.Uptime)
	s.InDelta(2.0/3.0, *bucket.Uptime, 0.001)
}

// Defect: a router of shards reads the stats from every shard, so one shard being down fails
// every app's stats page; or it reads only its own shard's shipped buckets.
func (s *ServerSuite) TestStatsOfShardsAreWhatEveryShardShippedWithAShardDown() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 100, true)
	client, served := s.onAShardDown()
	s.Require().NoError(served.ShipStats(context.Background(), s.base.Add(10*time.Minute)))
	_, err := served.GlobalDB().ExecContext(context.Background(), `
INSERT INTO shard_stats_hourly (shard, modality, customer_id, provider, model, bucket, audio_ms_total,
    characters_total, input_tokens_total, cached_input_tokens_total, output_tokens_total, images_total,
    cost_micros_total, request_count, error_count)
VALUES ('there', 'stt', ?, 'stub', 'stub-model', ?, 2000, 0, 0, 0, 0, 0, 0, 1, 0)`, s.customerID(), s.base)
	s.Require().NoError(err)

	var buckets []StatsBucket
	s.Require().Equal(http.StatusOK, client.do(http.MethodGet,
		fmt.Sprintf("/v1/stt/stats?granularity=hourly&from=%s&to=%s", s.from(), s.to(time.Hour)), nil, &buckets))

	s.Require().Len(buckets, 1)
	s.EqualValues(5000, buckets[0].AudioMsTotal)
	s.EqualValues(2, buckets[0].RequestCount)
}

func (s *ServerSuite) TestStatsAreReportedPerModality() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 100, true)
	s.recordSynthesis(s.base.Add(6*time.Minute), 128, 6400)
	s.rollup(time.Hour)

	transcription := s.stats("stt", "", time.Hour)
	s.Require().Len(transcription, 1, "the synthesis belongs to the other modality")
	s.EqualValues(3000, transcription[0].AudioMsTotal)

	synthesis := s.stats("tts", "", time.Hour)
	s.Require().Len(synthesis, 1)
	s.Equal("stub", synthesis[0].Provider)
	s.EqualValues(128, synthesis[0].CharactersTotal)
	s.EqualValues(6400, synthesis[0].CostMicrosTotal, "cost is aggregated alongside usage")
}

// Defect: the statistics by model named the decision model behind the router's checks
// (typesafe/jev-latest) as though the customer had chosen it.
func (s *ServerSuite) TestTheDecisionModelsStatsAreNamedForWhatItDidAndKeepTheirModel() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 100, true)
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality: "decision_model", CustomerID: s.customerID(), Provider: "typesafe", Model: "jev-latest",
		StartedAt: s.base.Add(6 * time.Minute), InputTokens: 443, OutputTokens: 21, Success: true,
	}))
	s.rollup(time.Hour)

	checks := s.stats("decision_model", "", time.Hour)
	s.Require().Len(checks, 1)
	s.Equal("Guardrail and turn-taking checks", checks[0].Label)
	s.Equal("typesafe", checks[0].Provider, "billing and support still read the real model")
	s.Equal("jev-latest", checks[0].Model)

	transcription := s.stats("stt", "", time.Hour)
	s.Require().Len(transcription, 1)
	s.Empty(transcription[0].Label, "a model the customer chose is shown as it is")
}

func (s *ServerSuite) TestStatsAreScopedToTheCallingCustomer() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 100, true)

	// Another customer's traffic in the same bucket must not show up.
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality:   "stt",
		CustomerID: s.utils.uuid(),
		Provider:   "stub",
		Model:      "stub-model",
		StartedAt:  s.base.Add(5 * time.Minute),
		AudioMs:    99000,
		Success:    true,
	}))
	s.rollup(time.Hour)

	buckets := s.stats("stt", "", time.Hour)
	s.Require().Len(buckets, 1)
	s.EqualValues(3000, buckets[0].AudioMsTotal)
}

func (s *ServerSuite) TestAnAppsBackendCannotRollUpAnotherAppsUsage() {
	project := map[string]string{"project": "support"}
	s.recordLabelled(s.base.Add(5*time.Minute), 3000, project)
	s.recordLabelled(s.base.Add(40*time.Minute), 2000, project)
	s.rollup(time.Hour)
	owner := s.app

	// Another app's backend, over a window that starts inside the hour the first app's
	// bucket covers.
	s.useApp(s.data.createApp())
	window := map[string]any{"granularity": "hourly",
		"from": s.base.Add(30 * time.Minute).Format(time.RFC3339), "to": s.to(time.Hour)}
	s.Equal(http.StatusUnauthorized, s.serverClient.do(http.MethodPost, "/v1/manage/stats/rollup", window, nil),
		"an app's backend is not staff")
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodPost, "/v1/stats/rollup", window, nil),
		"the rollup is no longer an app's operation")

	s.useApp(owner)
	var buckets []TagStatsBucket
	path := fmt.Sprintf("/v1/llm/stats/tags?key=project&from=%s&to=%s", s.from(), s.to(time.Hour))
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, path, nil, &buckets))
	s.Require().Len(buckets, 1)
	s.EqualValues(5000, buckets[0].CostMicrosTotal, "the first app's bucket keeps both requests")
	s.EqualValues(2, buckets[0].RequestCount)
}

func (s *ServerSuite) TestDailyGranularityCollapsesTheHours() {
	s.recordTurn(s.base.Add(1*time.Hour), 1000, 100, true)
	s.recordTurn(s.base.Add(6*time.Hour), 2000, 100, true)

	var rollup RollupResult
	s.Require().Equal(http.StatusOK, s.ops().do(http.MethodPost, "/v1/manage/stats/rollup",
		map[string]any{"granularity": "daily", "from": s.from(), "to": s.to(24 * time.Hour)}, &rollup))
	s.Equal(GranularityDaily, rollup.Granularity)

	path := fmt.Sprintf("/v1/stt/stats?granularity=daily&from=%s&to=%s",
		s.base.Add(-24*time.Hour).Format(time.RFC3339), s.to(24*time.Hour))
	var buckets []StatsBucket
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, path, nil, &buckets))
	s.Require().Len(buckets, 1, "both hours belong to the same day")
	s.EqualValues(3000, buckets[0].AudioMsTotal)
}

func (s *ServerSuite) TestSpendCoversEveryModalityWithoutARollup() {
	s.recordTurn(s.base.Add(5*time.Minute), 3000, 120, true)
	s.recordSynthesis(s.base.Add(6*time.Minute), 128, 6400)

	buckets := s.spend("granularity=daily")
	s.Require().Len(buckets, 2, "one group per modality, with no rollup having run")
	s.Equal("tts", buckets[0].Value, "the synthesis is what cost money")
	s.EqualValues(6400, buckets[0].CostMicrosTotal)
	s.Equal("stt", buckets[1].Value)
	s.EqualValues(1, buckets[1].RequestCount)
}

func (s *ServerSuite) TestSpendCanBeGroupedByACostLabel() {
	s.recordLabelled(s.base.Add(5*time.Minute), 6000, map[string]string{"product": "support"})
	s.recordLabelled(s.base.Add(6*time.Minute), 2000, map[string]string{"product": "sales"})
	s.recordSynthesis(s.base.Add(7*time.Minute), 64, 100)

	buckets := s.spend("group_by=product&granularity=daily")
	s.Require().Len(buckets, 3)
	s.Equal("support", buckets[0].Value)
	s.EqualValues(6000, buckets[0].CostMicrosTotal)
	s.Equal("sales", buckets[1].Value)
	s.Equal("", buckets[2].Value, "the synthesis carries no product, and is still part of the bill")
	s.EqualValues(100, buckets[2].CostMicrosTotal)
}

// A database that fails is the router's failure, and its text names the database's address.
func (s *ServerSuite) TestSpendTheDatabaseCannotReadIsAFailureWithNoDatabaseText() {
	label := s.utils.uuid()
	s.failQueries(label)

	status, payload := s.serverClient.call(http.MethodGet,
		fmt.Sprintf("/v1/stats/spend?group_by=%s&from=%s&to=%s", label, s.from(), s.to(24*time.Hour)), nil)

	s.Equal(http.StatusInternalServerError, status)
	s.NotContains(string(payload), "store:")
}

func (s *ServerSuite) TestTagStatsTheDatabaseCannotReadAreAFailureWithNoDatabaseText() {
	key := s.utils.uuid()
	s.failQueries(key)

	status, payload := s.serverClient.call(http.MethodGet,
		fmt.Sprintf("/v1/llm/stats/tags?key=%s&from=%s&to=%s", key, s.from(), s.to(time.Hour)), nil)

	s.Equal(http.StatusInternalServerError, status)
	s.NotContains(string(payload), "store:")
}

func (s *ServerSuite) TestTagKeysReportWhichLabelIsWorthABreakdown() {
	s.recordLabelled(s.base.Add(5*time.Minute), 6000,
		map[string]string{"product": "support", "environment": "production"})
	s.recordLabelled(s.base.Add(6*time.Minute), 2000,
		map[string]string{"product": "sales", "environment": "production"})

	var keys []TagKeySummary
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/stats/tags/keys?from="+s.from()+"&to="+s.to(24*time.Hour), nil, &keys))
	s.Require().Len(keys, 2)

	byKey := map[string]TagKeySummary{}
	for _, key := range keys {
		byKey[key.Key] = key
	}
	s.EqualValues(2, byKey["product"].ValueCount)
	s.InDelta(1.0, byKey["product"].Coverage, 0.001, "every request carries it")
	s.Require().Len(byKey["product"].TopValues, 2)
	s.Equal("support", byKey["product"].TopValues[0].Value, "biggest spend first")
	s.InDelta(0.75, byKey["product"].TopValues[0].Share, 0.001)
	s.EqualValues(1, byKey["environment"].ValueCount, "one value is context, not a breakdown")
}

func (s *ServerSuite) TestActivityReportsWhoUsedTheAgentsAndHowMuch() {
	ctx := context.Background()
	session := &store.AgentSession{
		ID:         s.utils.uuid(),
		CustomerID: s.customerID(),
		AgentName:  "docs",
		UserID:     "randy",
		CallerKind: "authenticated",
		State:      store.SessionRunning,
		CreatedAt:  s.base.Add(time.Minute),
	}
	s.Require().NoError(s.store.Sessions.Upsert(ctx, session))
	s.Require().NoError(s.store.Responses.Insert(ctx, &store.AgentResponse{
		ID:         s.utils.uuid(),
		SessionID:  session.ID,
		CustomerID: s.customerID(),
		Said:       "how much does it cost",
		CreatedAt:  s.base.Add(2 * time.Minute),
	}))

	var buckets []ActivityBucket
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/stats/activity?from="+s.from()+"&to="+s.to(24*time.Hour), nil, &buckets))
	s.Require().Len(buckets, 1)
	s.EqualValues(1, buckets[0].Sessions)
	s.EqualValues(1, buckets[0].Messages)
	s.EqualValues(1, buckets[0].ActiveUsers, "one person asked one thing")
	s.Zero(buckets[0].Calls, "nobody rang anybody")
}

func (s *ServerSuite) TestAgentStatsReportThePeakAndTheToolsCalled() {
	ctx := context.Background()
	session := &store.AgentSession{
		ID:         s.utils.uuid(),
		CustomerID: s.customerID(),
		AgentName:  "docs",
		State:      store.SessionRunning,
		CreatedAt:  s.base.Add(time.Minute),
	}
	s.Require().NoError(s.store.Sessions.Upsert(ctx, session))
	responseID := s.utils.uuid()
	s.Require().NoError(s.store.Responses.Insert(ctx, &store.AgentResponse{
		ID:         responseID,
		SessionID:  session.ID,
		CustomerID: s.customerID(),
		CreatedAt:  s.base.Add(2 * time.Minute),
	}))
	s.Require().NoError(s.store.ResponseItems.InsertMany(ctx, []store.AgentResponseItem{
		{ResponseID: responseID, Ordinal: 0, SessionID: session.ID, Kind: store.ItemToolCall,
			ToolName: "lookup_order", Payload: map[string]any{"call_id": "c1"}, At: s.base.Add(2 * time.Minute)},
		{ResponseID: responseID, Ordinal: 1, SessionID: session.ID, Kind: store.ItemToolResult,
			ToolName: "lookup_order", Text: "shipped", Payload: map[string]any{"call_id": "c1"},
			At: s.base.Add(2*time.Minute + 250*time.Millisecond)},
	}))

	var stats AgentStats
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet,
		"/v1/stats/agents?from="+s.from()+"&to="+s.to(24*time.Hour), nil, &stats))
	s.EqualValues(1, stats.PeakConcurrentSessions)
	s.EqualValues(1, stats.ToolCalls.Calls)
	s.Require().Len(stats.Tools, 1)
	s.Equal("lookup_order", stats.Tools[0].Tool)
	s.Require().NotNil(stats.Tools[0].AvgMs)
	s.InDelta(250, *stats.Tools[0].AvgMs, 0.01)
	s.EqualValues(1, stats.Sessions)
	s.Require().NotNil(stats.Tools[0].SessionShare)
	s.InDelta(1, *stats.Tools[0].SessionShare, 0.001, "the one session that took a turn called it")
	s.Require().NotNil(stats.Tools[0].AvgTurnsBeforeUse)
	s.Zero(*stats.Tools[0].AvgTurnsBeforeUse, "it was called on the first turn")
}

func (s *ServerSuite) TestAgentStatsOfAnAgentThatIsNotTheCallersAreNotFound() {
	var failure map[string]any
	s.Equal(http.StatusNotFound, s.serverClient.do(http.MethodGet,
		"/v1/stats/agents?from="+s.from()+"&to="+s.to(24*time.Hour)+"&agent="+s.utils.uuid(), nil, &failure))
}

func (s *ServerSuite) TestProvidersReportLiveHealth() {
	// Health is kept per model in the Redis every suite shares, and VoicesSuite records a
	// failure for this one (key: live.go, healthKey). Availability is read from all of it, so
	// the test starts from none. The key is the one this test reads and VoicesSuite writes,
	// so deleting it and refreshing the router's copy starts clean; no other key is touched.
	redis := s.live.ShardRedis()
	s.Require().NoError(redis.Do(s.T().Context(),
		redis.B().Del().Key("health:stt:stub:stub-model").Build()).Error())
	s.Require().NoError(s.live.Refresh(s.T().Context()))
	s.Require().NoError(s.live.RecordRequest(context.Background(), live.Usage{
		Modality: "stt", CustomerID: s.customerID(),
		Provider: "stub", Model: "stub-model",
		LatencyMs: 150, AudioMs: 1000, Success: true,
	}))

	var providers []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/stt/providers", nil, &providers))

	var routed *Provider
	for i := range providers {
		if providers[i].Model == "stub-model" {
			routed = &providers[i]
		}
	}
	s.Require().NotNil(routed)
	s.Positive(routed.Health.Requests, "health should come from the live counters")
	s.True(routed.Health.Available)
}

func (s *ServerSuite) TestAProviderShowsTheTokenRatesItIsBilledAt() {
	var providers []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/llm/providers", nil, &providers))

	prices := map[string]*ProviderPrice{}
	for _, provider := range providers {
		prices[provider.Provider+"/"+provider.Model] = provider.Price
	}
	s.Require().Contains(prices, "counted/counted-model")
	s.Require().NotNil(prices["counted/counted-model"])
	s.Equal(pointerTo(1.0), prices["counted/counted-model"].PerMillionInputTokens)
	s.Equal(pointerTo(10.0), prices["counted/counted-model"].PerMillionOutputTokens)
	s.Nil(prices["stub/stub-model"], "a model billed by no token has no token rates")
}

func (s *ServerSuite) TestAnSTSProviderListsItsVoicesAndOtherModalitiesLeaveThemOut() {
	var stsProviders []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/sts/providers", nil, &stsProviders))

	s.Require().Len(stsProviders, 1)
	s.Require().Len(stsProviders[0].Voices, 2)
	s.Equal("alpha", stsProviders[0].Voices[0].Id)
	s.Equal("Alpha", stsProviders[0].Voices[0].Name)
	s.Equal(pointerTo("Warm, natural"), stsProviders[0].Voices[0].Description)
	s.Equal(pointerTo("female"), stsProviders[0].Voices[0].Gender)
	s.Equal(pointerTo(true), stsProviders[0].Voices[0].Default)
	s.Equal("beta", stsProviders[0].Voices[1].Id)
	s.Nil(stsProviders[0].Voices[1].Default)

	status, raw := s.serverClient.call(http.MethodGet, "/v1/llm/providers", nil)
	s.Require().Equal(http.StatusOK, status)
	var llmProviders []map[string]any
	s.Require().NoError(json.Unmarshal(raw, &llmProviders))
	s.Require().NotEmpty(llmProviders)
	for _, provider := range llmProviders {
		s.NotContains(provider, "voices", "non-STS providers omit voices")
	}
}

func (s *ServerSuite) TestAModelThatServedRequestsHasAShareOfThem() {
	var providers []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/stt/providers", nil, &providers))

	s.Require().NotEmpty(providers)
	for _, provider := range providers {
		s.Require().NotNil(provider.UsageShare)
		s.GreaterOrEqual(*provider.UsageShare, 0.0)
		s.LessOrEqual(*provider.UsageShare, 1.0)
		if provider.Model == "stub-model" {
			s.Positive(*provider.UsageShare, "another customer's requests count towards popularity")
		}
	}
}

func (s *ServerSuite) TestAModelListsTheOptionsItCanBeAskedFor() {
	var providers []Provider
	s.Require().Equal(http.StatusOK,
		s.serverClient.do(http.MethodGet, "/v1/stt/providers", nil, &providers))

	var supports []string
	for _, provider := range providers {
		if provider.Model == "stub-model" {
			supports = provider.Supports
		}
	}
	s.Contains(supports, "keyterms", "the stub declares every term")
}

func (s *ServerSuite) TestNobodyIsToldWhatAnAppSpentWithoutCredentials() {
	s.Equal(http.StatusUnauthorized, s.unauthenticatedClient.do(http.MethodGet,
		"/v1/stats/spend?granularity=daily&from="+s.from()+"&to="+s.to(24*time.Hour), nil, nil))
}

// recordWho stores billable work of app, billed to organization, for user under categories.
func (s *ServerSuite) recordWho(app, organization string, costMicros int64, user string, categories ...string) {
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality: "llm", CustomerID: app, OrganizationID: organization, APIKey: "key-" + app, UserID: user,
		UsageCategories: categories, Provider: "stub", Model: "stub-llm", StartedAt: s.base.Add(5 * time.Minute),
		CostMicros: costMicros, Billable: true, Success: true,
	}))
}

// sibling is another app of the suite's app's organization.
func (s *ServerSuite) sibling() string {
	app := store.App{OrganizationID: s.app.organization.ID, Name: "app-" + s.utils.uuid()}
	s.Require().NoError(s.store.Apps.Insert(context.Background(), &app))
	return app.ID
}

// spentBy is each group's spend, by value.
func spentBy(buckets []SpendBucket) map[string]int64 {
	spent := map[string]int64{}
	for _, bucket := range buckets {
		spent[bucket.Value] += bucket.CostMicrosTotal
	}
	return spent
}

func (s *ServerSuite) TestSpendByUserAcrossTheOrganization() {
	organization, sibling := s.app.organization.ID, s.sibling()
	s.recordWho(s.customerID(), organization, 1_000, "u1")
	s.recordWho(sibling, organization, 2_000, "u1")
	s.recordWho(sibling, organization, 4_000, "")
	s.recordWho(s.data.createApp().app.ID, "another-"+s.utils.uuid(), 8_000, "u1")

	s.Equal(map[string]int64{s.customerID() + "/u1": 1_000, sibling + "/u1": 2_000, "": 4_000},
		spentBy(s.spend("group_by=who%3Auser&granularity=daily&scope=organization")),
		"one user id in two apps is two users, and another organization's work is not counted")
	s.Equal(map[string]int64{"u1": 1_000}, spentBy(s.spend("group_by=who%3Auser&granularity=daily")), "the app alone, by default")
	s.Equal(map[string]int64{s.customerID(): 1_000, sibling: 6_000}, spentBy(s.spend("group_by=who%3Aapp&granularity=daily&scope=organization")))
	s.Equal(map[string]int64{"key-" + s.customerID(): 1_000, "key-" + sibling: 6_000},
		spentBy(s.spend("group_by=who%3Aorigin&granularity=daily&scope=organization")))
}

func (s *ServerSuite) TestALabelValuedOtherIsKeptApartFromTheRest() {
	for value, cost := range map[string]int64{"other": 5_000, "a": 3_000, "b": 1_000, "c": 500} {
		s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
			Modality: "llm", CustomerID: s.customerID(), OrganizationID: s.app.organization.ID, APIKey: "key",
			Provider: "stub", Model: "stub-llm", StartedAt: s.base.Add(5 * time.Minute), CostMicros: cost,
			Billable: true, Success: true, Tags: map[string]string{"project": value},
		}))
	}

	type row struct {
		value string
		other bool
	}
	spent := map[row]int64{}
	for _, bucket := range s.spend("group_by=project&granularity=daily&limit=2") {
		spent[row{bucket.Value, bucket.Other}] += bucket.CostMicrosTotal
	}

	s.Equal(map[row]int64{{"other", false}: 5_000, {"a", false}: 3_000, {"other", true}: 1_500}, spent)
}

// who:origin groups by the key or origin that started the work (AI-2811).
func (s *ServerSuite) TestSpendByOrigin() {
	organization := s.app.organization.ID
	s.recordWho(s.customerID(), organization, 1_000, "")
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality: "stt", CustomerID: s.customerID(), OrganizationID: organization, APIKey: "hook:chat",
		Provider: "stub", Model: "stub-stt", StartedAt: s.base.Add(5 * time.Minute), CostMicros: 2_000, Billable: true, Success: true,
	}))

	want := map[string]int64{"key-" + s.customerID(): 1_000, "hook:chat": 2_000}
	s.Equal(want, spentBy(s.spend("group_by=who%3Aorigin&granularity=daily")))
}

// who:api_key was who:origin's name until AI-2851. Read as a cost label it would answer the whole
// spend as one group, so it is refused.
func (s *ServerSuite) TestSpendRefusesTheOldGroupByWhoAPIKey() {
	s.recordWho(s.customerID(), s.app.organization.ID, 1_000, "")

	path := fmt.Sprintf("/v1/stats/spend?group_by=who%%3Aapi_key&granularity=daily&from=%s&to=%s", s.from(), s.to(24*time.Hour))
	status, message := s.serverClient.failure(http.MethodGet, path, nil)

	s.Equal(http.StatusBadRequest, status, message)
	s.Contains(message, `the group_by value "who:api_key" is not accepted: use "who:origin"`)
}

func (s *ServerSuite) TestSpendByCategoryCountsARowInEach() {
	organization := s.app.organization.ID
	s.recordWho(s.customerID(), organization, 1_000, "", "support", "billing", "team:finance")
	s.recordWho(s.customerID(), organization, 2_000, "")

	s.Equal(map[string]int64{"support": 1_000, "billing": 1_000, "": 2_000},
		spentBy(s.spend("group_by=who%3Acategory&granularity=daily")), "a row counts in each of its categories, and its team in none")
}

func (s *ServerSuite) TestSpendByTeam() {
	organization := s.app.organization.ID
	s.recordWho(s.customerID(), organization, 1_000, "", "team:finance", "support")
	s.recordWho(s.customerID(), organization, 2_000, "", "team:sales")
	s.recordWho(s.customerID(), organization, 4_000, "")

	s.Equal(map[string]int64{"finance": 1_000, "sales": 2_000, "": 4_000}, spentBy(s.spend("group_by=who%3Ateam&granularity=daily")))
	for value := range spentBy(s.spend("group_by=who%3Acategory&granularity=daily")) {
		s.NotContains(value, "team:")
	}
}

func (s *ServerSuite) TestALabelNamedLikeWhoAskedIsStillALabel() {
	s.recordLabelled(s.base.Add(5*time.Minute), 6000, map[string]string{"app": "1234", "team": "moderation"})

	s.Equal(map[string]int64{"1234": 6000}, spentBy(s.spend("group_by=app&granularity=daily")))
	s.Equal(map[string]int64{"moderation": 6000}, spentBy(s.spend("group_by=team&granularity=daily")))
	s.Equal(map[string]int64{s.customerID(): 6000}, spentBy(s.spend("group_by=who%3Aapp&granularity=daily")))
}

func (s *ServerSuite) TestSpendForTheOrganizationIsServerSideOnly() {
	path := "/v1/stats/spend?scope=organization&from=" + s.from() + "&to=" + s.to(24*time.Hour)

	status, failure := s.client.failure(http.MethodGet, path, nil)

	s.Equal(http.StatusForbidden, status, failure)
	s.Contains(failure, "only a server-side caller can call this operation")
}

var statisticsPaths = []string{"/v1/turns/stats?", "/v1/stt/stats?", "/v1/llm/stats/tags?key=project&", "/v1/stats/spend?"}

func windowQuery(from, to time.Time) string {
	return "from=" + url.QueryEscape(from.Format(time.RFC3339)) + "&to=" + url.QueryEscape(to.Format(time.RFC3339))
}

// Defect: an hourly window of any width is read, and a wide one fails with a 500 after seconds
// of database work, or the hourly limit is wrong.
func (s *ServerSuite) TestStatisticsRefuseAnHourlyWindowWiderThan31Days() {
	for _, path := range statisticsPaths {
		from := s.base.Add(-31*24*time.Hour - time.Hour)
		status, message := s.serverClient.failure(http.MethodGet, path+"granularity=hourly&"+windowQuery(from, s.base), nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(message, `the window is 32 days long: with granularity "hourly", it must be 31 days or shorter`, path)
	}
}

// Defect: a daily window of any width is read, or the daily limit is wrong.
func (s *ServerSuite) TestStatisticsRefuseADailyWindowWiderThan400Days() {
	for _, path := range statisticsPaths {
		from := s.base.Add(-400*24*time.Hour - time.Hour)
		status, message := s.serverClient.failure(http.MethodGet, path+"granularity=daily&"+windowQuery(from, s.base), nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(message, `the window is 401 days long: with granularity "daily", it must be 400 days or shorter`, path)
	}
}

// Defect: a request with no granularity escapes the limit, or gets the daily one.
func (s *ServerSuite) TestStatisticsWithoutGranularityGetTheHourlyLimit() {
	for _, path := range statisticsPaths {
		from := s.base.Add(-31*24*time.Hour - time.Hour)
		status, message := s.serverClient.failure(http.MethodGet, path+windowQuery(from, s.base), nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(message, `the window is 32 days long: with granularity "hourly", it must be 31 days or shorter`, path)
	}
}

// Defect: an hourly window exactly at the limit is refused (off by one), or the limit is smaller
// than the spec says.
func (s *ServerSuite) TestStatisticsAnswerAnHourlyWindowOf31Days() {
	for _, path := range statisticsPaths {
		from := s.base.Add(-31 * 24 * time.Hour)
		status, payload := s.serverClient.call(http.MethodGet, path+"granularity=hourly&"+windowQuery(from, s.base), nil)

		s.Equal(http.StatusOK, status, "%s: %s", path, payload)
	}
}

// Defect: a daily window exactly at the limit is refused (off by one), or the limit is smaller
// than the spec says.
func (s *ServerSuite) TestStatisticsAnswerADailyWindowOf400Days() {
	for _, path := range statisticsPaths {
		from := s.base.Add(-400 * 24 * time.Hour)
		status, payload := s.serverClient.call(http.MethodGet, path+"granularity=daily&"+windowQuery(from, s.base), nil)

		s.Equal(http.StatusOK, status, "%s: %s", path, payload)
	}
}

// Defect: the end in the future counts into the span, so Volt's "this month" or a custom range
// with a future end is refused.
func (s *ServerSuite) TestStatisticsAnswerAWindowEndingInTheFutureWithinTheirLimit() {
	now := time.Now().UTC()
	day := 24 * time.Hour
	for _, path := range statisticsPaths {
		for _, from := range []time.Time{now.Add(-368 * day), now.Add(-399 * day)} {
			status, payload := s.serverClient.call(http.MethodGet,
				path+"granularity=daily&"+windowQuery(from, now.Add(30*day)), nil)

			s.Equal(http.StatusOK, status, "%s: %s", path, payload)
		}
	}
}

// Defect: a window that starts in the future counts as wide, or fails on a negative span.
func (s *ServerSuite) TestStatisticsAnswerAWindowStartingInTheFuture() {
	now := time.Now().UTC()
	day := 24 * time.Hour
	for _, path := range statisticsPaths {
		status, payload := s.serverClient.call(http.MethodGet,
			path+"granularity=daily&"+windowQuery(now.Add(day), now.Add(500*day)), nil)

		s.Equal(http.StatusOK, status, "%s: %s", path, payload)
	}
}

// Defect: a future end lifts the limit, so a window far above it is answered.
func (s *ServerSuite) TestStatisticsRefuseAWindowEndingInTheFutureAboveTheirLimit() {
	now := time.Now().UTC()
	day := 24 * time.Hour
	for _, path := range statisticsPaths {
		status, message := s.serverClient.failure(http.MethodGet,
			path+"granularity=daily&"+windowQuery(now.Add(-401*day), now.Add(30*day)), nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Contains(message, `with granularity "daily", it must be 400 days or shorter`, path)
	}
}

// Defect: a from too far back for time.Duration overflows the day count, so the message
// gives a negative span.
func (s *ServerSuite) TestStatisticsRefuseAWindowFromTheZeroTime() {
	for _, path := range statisticsPaths {
		status, message := s.serverClient.failure(http.MethodGet, path+windowQuery(time.Time{}, s.base), nil)

		s.Equal(http.StatusBadRequest, status, path)
		s.Regexp(`the window is [1-9][0-9]* days long`, message, path)
	}
}

// from and to are the window a statistic is asked for, as the API spells it.
func (s *ServerSuite) from() string { return s.base.Format(time.RFC3339) }

func (s *ServerSuite) to(after time.Duration) string {
	return s.base.Add(after).Format(time.RFC3339)
}

// rollup writes the buckets for the window, which is what the stats endpoints read.
func (s *ServerSuite) rollup(window time.Duration) {
	s.Require().Equal(http.StatusOK, s.ops().do(http.MethodPost, "/v1/manage/stats/rollup",
		map[string]any{"from": s.from(), "to": s.to(window)}, nil))
}

// ops is Stream staff's tooling, which runs the rollup with a Manage JWT and no app.
func (s *ServerSuite) ops() *testClient {
	return s.staffClient()
}

// stats reads one modality's buckets over the window.
func (s *ServerSuite) stats(modality, options string, window time.Duration) []StatsBucket {
	path := fmt.Sprintf("/v1/%s/stats?from=%s&to=%s", modality, s.from(), s.to(window))
	if options != "" {
		path += "&" + options
	}
	var buckets []StatsBucket
	s.Require().Equal(http.StatusOK, s.serverClient.do(http.MethodGet, path, nil, &buckets))
	return buckets
}

// spend reads what the app spent over a day.
func (s *ServerSuite) spend(options string) []SpendBucket {
	path := fmt.Sprintf("/v1/stats/spend?%s&from=%s&to=%s", options, s.from(), s.to(24*time.Hour))
	status, payload := s.serverClient.call(http.MethodGet, path, nil)
	s.Require().Equal(http.StatusOK, status, string(payload))
	var buckets []SpendBucket
	s.Require().NoError(json.Unmarshal(payload, &buckets))
	return buckets
}

// recordTurn stores a completed speech-to-text turn for the suite's app.
func (s *ServerSuite) recordTurn(at time.Time, audioMs int64, latencyMs float64, success bool) {
	request := &store.Request{
		Modality:   "stt",
		CustomerID: s.customerID(),
		Provider:   "stub",
		Model:      "stub-model",
		StartedAt:  at,
		AudioMs:    audioMs,
		LatencyMs:  &latencyMs,
		Success:    success,
	}
	if !success {
		request.ErrorCode = "provider_fatal"
	}
	s.Require().NoError(insertRequest(context.Background(), s.store, request))
}

// recordSynthesis stores a completed text-to-speech synthesis for the suite's app.
func (s *ServerSuite) recordSynthesis(at time.Time, characters, costMicros int64) {
	latencyMs := 180.0
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality:   "tts",
		CustomerID: s.customerID(),
		Provider:   "stub",
		Model:      "stub-voice",
		StartedAt:  at,
		AudioMs:    2500,
		Characters: characters,
		CostMicros: costMicros,
		LatencyMs:  &latencyMs,
		Success:    true,
	}))
}

// recordLabelled stores a completed LLM completion carrying the app's own cost labels.
func (s *ServerSuite) recordLabelled(at time.Time, costMicros int64, tags map[string]string) {
	latencyMs := 320.0
	s.Require().NoError(insertRequest(context.Background(), s.store, &store.Request{
		Modality:     "llm",
		CustomerID:   s.customerID(),
		Provider:     "stub",
		Model:        "stub-llm",
		Tags:         tags,
		StartedAt:    at,
		InputTokens:  400,
		OutputTokens: 120,
		CostMicros:   costMicros,
		LatencyMs:    &latencyMs,
		Success:      true,
	}))
}
