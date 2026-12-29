//go:build integration

package stsrouter

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"

	"github.com/GetStream/Vision-Agents/acceleration/internal/live"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/pricing/pricingtest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/geminilive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/muse"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openailive"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sts/openairealtime"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv"
	"github.com/GetStream/Vision-Agents/acceleration/internal/testenv/redisready"
)

// MeteringSuite holds conversations with the real adapters, against a vendor's socket that
// plays back what the vendor sent, through a session over the built-in price list into a
// database of its own, and reads back the rows they stored.
type MeteringSuite struct {
	suite.Suite
	ctx    context.Context
	store  *store.Store
	live   *live.Client
	config routing.Config
	prices *pricing.List
}

func TestMeteringSuite(t *testing.T) {
	suite.Run(t, new(MeteringSuite))
}

func (s *MeteringSuite) SetupSuite() {
	dsn := os.Getenv("ROUTER_POSTGRES_DSN")
	if dsn == "" {
		s.T().Skip("ROUTER_POSTGRES_DSN not set")
	}
	s.ctx = context.Background()
	opened, err := store.Open(testenv.Database(dsn, "stsmeter"))
	s.Require().NoError(err)
	s.Require().NoError(opened.Migrate(s.ctx))
	s.store = opened
	s.T().Cleanup(func() { s.Require().NoError(opened.Close()) })

	s.config, err = routing.DefaultConfig()
	s.Require().NoError(err)
	listed, err := routing.Prices(s.config, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Require().NoError(err)
	// At the vendors' rates, so each cost below is what a vendor's published rate makes of the
	// seconds and tokens it billed.
	s.prices, err = pricing.NewList("vendor", pricing.AllAtCost(listed.Entries()), slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Require().NoError(err)

	address := os.Getenv("ROUTER_REDIS_ADDR")
	if address == "" {
		s.T().Skip("ROUTER_REDIS_ADDR not set")
	}
	s.live, err = redisready.Retry(address, func() (*live.Client, error) { return live.New(live.Options{Address: address}) })
	s.Require().NoError(err)
	s.T().Cleanup(s.live.Close)
}

// health is how many requests the provider's live health has counted.
func (s *MeteringSuite) health(modality routing.Modality, provider, model string) int64 {
	health, err := s.live.Health(s.ctx, string(modality), provider, model)
	s.Require().NoError(err)
	return health.Requests
}

// pricedWith is priced for an item carrying selector attributes (such as video=true).
func (s *MeteringSuite) pricedWith(modality routing.Modality, name string, attributes map[string]string, used pricing.Quantities) int64 {
	provider, model, _ := strings.Cut(name, "/")
	return pricingtest.Micros(s.T(), s.prices, pricing.Item{Modality: string(modality), Provider: provider, Model: model,
		Region: pricing.RegionUS, Attributes: attributes}, used)
}

// priced is what used costs at the suite's prices for the model of that modality, read from
// vendor.json so a price change there leaves the tests passing.
func (s *MeteringSuite) priced(modality routing.Modality, name string, used pricing.Quantities) int64 {
	return s.pricedWith(modality, name, nil, used)
}

// spent is what the customer has spent on the modality, as the live counters have it.
func (s *MeteringSuite) spent(modality routing.Modality, customer string) int64 {
	usage, err := s.live.Usage(s.ctx, string(modality), customer)
	s.Require().NoError(err)
	return usage.CostMicros
}

// builtIn is the built-in config's speech-to-speech provider of that name.
func (s *MeteringSuite) builtIn(name string) routing.ProviderConfig {
	for _, provider := range s.config[routing.STS].Providers {
		if provider.Name() == name {
			return provider
		}
	}
	s.FailNow("the built-in config has no " + name)
	return routing.ProviderConfig{}
}

// vendorSocket is a vendor's socket for one session. It sends hello once connected, answers
// each client frame named in replies, and sends whatever the test hands it, in order.
type vendorSocket struct {
	server  *httptest.Server
	hello   string
	replies map[string]string

	mu   sync.Mutex
	conn *websocket.Conn
	open chan struct{}
}

func (s *MeteringSuite) vendorSocket(hello string, replies map[string]string) *vendorSocket {
	socket := &vendorSocket{hello: hello, replies: replies, open: make(chan struct{})}
	upgrader := websocket.Upgrader{}
	socket.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		socket.mu.Lock()
		socket.conn = conn
		socket.mu.Unlock()
		if socket.hello != "" {
			socket.send(socket.hello)
		}
		close(socket.open)
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame struct {
				Type      string `json:"type"`
				EventType string `json:"event_type"`
			}
			_ = json.Unmarshal(raw, &frame)
			kind := frame.Type
			if kind == "" {
				kind = frame.EventType
			}
			if reply, ok := socket.replies[kind]; ok {
				socket.send(reply)
			}
		}
	}))
	s.T().Cleanup(socket.server.Close)
	return socket
}

func (v *vendorSocket) url() string { return "ws://" + strings.TrimPrefix(v.server.URL, "http://") }

// send writes one frame to the client, and returns once it has gone.
func (v *vendorSocket) send(frame string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	_ = v.conn.WriteMessage(websocket.TextMessage, []byte(frame))
}

// rows is what the customer's session stored, in the order it was written.
func (s *MeteringSuite) rows(customer string) []store.Request {
	rows, err := s.storedRows(customer)
	s.Require().NoError(err)
	return rows
}

func (s *MeteringSuite) storedRows(customer string) ([]store.Request, error) {
	var rows []store.Request
	err := s.store.GlobalDB().NewSelect().Model(&rows).Where("customer_id = ?", customer).Order("id").Scan(s.ctx)
	return rows, err
}

// healthIs reports whether the provider's live health has counted want requests.
func (s *MeteringSuite) healthIs(modality routing.Modality, provider, model string, want int64) func() bool {
	return func() bool {
		health, err := s.live.Health(s.ctx, string(modality), provider, model)
		return err == nil && health.Requests == want
	}
}

// spentAsStored reports whether the customer has stored rows, and the live counters hold what
// each modality's rows cost.
func (s *MeteringSuite) spentAsStored(customer string, rows int) func() bool {
	return func() bool {
		stored, err := s.storedRows(customer)
		if err != nil || len(stored) != rows {
			return false
		}
		cost := map[string]int64{}
		for _, row := range stored {
			cost[row.Modality] += row.CostMicros
		}
		for modality, want := range cost {
			usage, err := s.live.Usage(s.ctx, modality, customer)
			if err != nil || usage.CostMicros != want {
				return false
			}
		}
		return true
	}
}

// session opens a session of the built-in model name over the started provider.
func (s *MeteringSuite) session(provider sts.STS, name string) (*Session, *routing.Recorder, string) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	s.Require().NoError(provider.Start(ctx))
	customer := uuid.NewString()
	recorder := routing.NewRecorder(routing.STS, s.store, s.live, s.prices, slog.New(slog.NewTextHandler(io.Discard, nil)))
	owner := routing.Owner{CustomerID: customer, AgentID: agentID, Attribution: attributed}
	return newSession(context.Background(), provider, s.builtIn(name), owner, recorder, recorder.For(routing.LLM), nil), recorder, customer
}

// attributed is who every session here is billed to and asked for by, which every row it
// writes, its side rows included, names.
var attributed = routing.Attribution{OrganizationID: "org-1", APIKey: "key-1", UserID: "user-1"}

// agentID is the agent every session here talks for.
const agentID = "agent-1"

// requireAttributed checks a row names who the session was billed to and asked for by.
func (s *MeteringSuite) requireAttributed(row store.Request) {
	s.Equal(attributed.OrganizationID, row.OrganizationID)
	s.Equal(attributed.APIKey, row.APIKey)
	s.Equal(attributed.UserID, row.UserID)
}

// closed closes the session and waits for every row it wrote. Closing the recorder skips the live
// rows still queued, so a test that reads the live counters afterwards passes what it waits for first.
func (s *MeteringSuite) closed(session *Session, recorder *routing.Recorder, counted ...func() bool) {
	s.Require().NoError(session.Close())
	for range session.Events() {
	}
	if len(counted) > 0 {
		s.Require().Eventually(func() bool {
			for _, reached := range counted {
				if !reached() {
					return false
				}
			}
			return true
		}, 5*time.Second, 10*time.Millisecond, "the live counters take the rows before the recorder closes")
	}
	recorder.Close()
}

// audible is that much of the model saying something, as GPT-Live sends it.
func audible(ms int) string {
	samples := make([]byte, openailive.SampleRate*ms/1000*2)
	for i := 0; i < len(samples); i += 2 {
		binary.LittleEndian.PutUint16(samples[i:], uint16(int16(8_000)))
	}
	return base64.StdEncoding.EncodeToString(samples)
}

// TestGPTLiveBillsSessionSecondsAndTheBackend plays back a recorded 30-second session on a
// gpt-5.6-luna backend: the seconds at 13 and 28 and 29 as it closed, and two backend
// responses, the first sent twice.
func (s *MeteringSuite) TestGPTLiveBillsSessionSecondsAndTheBackend() {
	backend := func(id string, input, output, reasoning int) string {
		raw, _ := json.Marshal(map[string]any{"type": "response.event", "event": map[string]any{
			"type": "response.completed", "response": map[string]any{
				"id": id, "model": "gpt-5.6-luna", "status": "completed", "service_tier": "default",
				"usage": map[string]any{
					"input_tokens": input, "input_tokens_details": map[string]any{"cached_tokens": 0, "cache_write_tokens": 0},
					"output_tokens": output, "output_tokens_details": map[string]any{"reasoning_tokens": reasoning},
					"total_tokens": input + output,
				},
			},
		}})
		return string(raw)
	}
	socket := s.vendorSocket("", map[string]string{
		"session.start": `{"type":"session.started","session":{"id":"sess_1","model":"gpt-live-1"}}`,
		"session.close": `{"type":"session.closed","reason":"close_requested","usage":{"seconds":29.0}}`,
	})
	provider, err := openailive.New(openailive.Options{
		APIKey: "k", Model: "gpt-live-1", URL: socket.url(), Backend: "gpt-5.6-luna", HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	voiceHealth, backendHealth := s.health(routing.STS, "openai", "gpt-live-1"), s.health(routing.LLM, "openai", "gpt-5.6-luna")
	session, recorder, customer := s.session(provider, "openai/gpt-live-1")
	<-socket.open

	s.Require().NoError(session.ProcessAudio(sts.PcmData{Samples: make([]int16, sts.InputSampleRate), SampleRate: sts.InputSampleRate, Channels: 1}, sts.Participant{}))
	socket.send(`{"type":"session.output_audio.delta","delta":"` + audible(200) + `"}`)
	socket.send(`{"type":"session.usage.updated","usage":{"seconds":13.0}}`)
	socket.send(backend("resp_1", 890, 31, 10))
	socket.send(backend("resp_2", 946, 15, 0))
	socket.send(backend("resp_1", 890, 31, 10))
	socket.send(`{"type":"session.usage.updated","usage":{"seconds":28.0}}`)
	s.closed(session, recorder, s.spentAsStored(customer, 6), s.healthIs(routing.STS, "openai", "gpt-live-1", voiceHealth+1))

	var seconds, backends, replies []store.Request
	for _, row := range s.rows(customer) {
		switch {
		case row.Modality == string(routing.LLM):
			backends = append(backends, row)
		case row.Meters[pricing.SessionSeconds] != 0:
			seconds = append(seconds, row)
		default:
			replies = append(replies, row)
		}
	}

	s.Require().Len(seconds, 3)
	var billed []int64
	for _, row := range seconds {
		billed = append(billed, row.Meters[pricing.SessionSeconds])
		s.Equal(session.id, row.OperationID)
		s.True(row.Billable)
		s.requireAttributed(row)
	}
	s.Equal([]int64{13, 15, 1}, billed, "the seconds since each report, adding up to the 29 it closed at")
	second := func(n int64) int64 {
		return s.priced(routing.STS, "openai/gpt-live-1", pricing.Quantities{pricing.SessionSeconds: n})
	}
	s.Equal([]int64{second(13), second(15), second(1)}, []int64{seconds[0].CostMicros, seconds[1].CostMicros, seconds[2].CostMicros},
		"at gpt-live-1's rate a second")
	first := s.priced(routing.LLM, "openai/gpt-5.6-luna", pricing.Quantities{pricing.InputTokens: 890, pricing.OutputTokens: 31})
	next := s.priced(routing.LLM, "openai/gpt-5.6-luna", pricing.Quantities{pricing.InputTokens: 946, pricing.OutputTokens: 15})

	s.Require().Len(backends, 2, "a backend response sent twice is billed once")
	s.Equal("openai", backends[0].Provider)
	s.Equal("gpt-5.6-luna", backends[0].Model)
	s.EqualValues(890, backends[0].InputTokens)
	s.EqualValues(31, backends[0].OutputTokens)
	s.Equal(map[string]string{parentSession: session.id, "service_tier": "default", "reasoning_tokens": "10"}, backends[0].Attributes)
	s.Equal(first, backends[0].CostMicros, "priced as gpt-5.6-luna")
	s.Equal(next, backends[1].CostMicros)
	s.Equal(session.id, backends[1].Attributes[parentSession])
	s.requireAttributed(backends[0])

	s.Require().Len(replies, 1, "the reply is still recorded, for its timing")
	s.False(replies[0].Billable, "the seconds are the bill")
	s.Zero(replies[0].CostMicros, "given away, so it costs nothing on the row")
	s.EqualValues(1_000, replies[0].AudioMs, "the caller's second is kept for its timing")
	s.Zero(replies[0].BaseCostMicros, "the vendor's cost is on the seconds, not counted again here")

	s.Equal(voiceHealth+1, s.health(routing.STS, "openai", "gpt-live-1"), "only the reply measures the voice")
	s.Equal(backendHealth, s.health(routing.LLM, "openai", "gpt-5.6-luna"), "a relayed backend response times nothing")
	s.Equal(second(13)+second(15)+second(1), s.spent(routing.STS, customer), "the seconds are spent, and the free reply is not")
	s.Equal(first+next, s.spent(routing.LLM, customer), "the backend is spent though it measures nothing")
}

// TestGPTLiveBillsOnlyItsSecondsWhenTheCallerSpeaksAfterTheLastReply: a 10-second session,
// one reply, and 2 s of the caller after it. The seconds are the whole bill: the reply is free,
// and the audio after it is no row of its own, in the table or in any sum of what was paid.
func (s *MeteringSuite) TestGPTLiveBillsOnlyItsSecondsWhenTheCallerSpeaksAfterTheLastReply() {
	socket := s.vendorSocket("", map[string]string{
		"session.start": `{"type":"session.started","session":{"id":"sess_1","model":"gpt-live-1"}}`,
		"session.close": `{"type":"session.closed","reason":"close_requested","usage":{"seconds":10.0}}`,
	})
	provider, err := openailive.New(openailive.Options{
		APIKey: "k", Model: "gpt-live-1", URL: socket.url(), HandshakeTimeout: 5 * time.Second, ReplyGap: 50 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	since := time.Now().Add(-time.Minute)
	session, recorder, customer := s.session(provider, "openai/gpt-live-1")
	<-socket.open
	caller := func(ms int) sts.PcmData {
		return sts.PcmData{Samples: make([]int16, sts.InputSampleRate*ms/1000), SampleRate: sts.InputSampleRate, Channels: 1}
	}

	s.Require().NoError(session.ProcessAudio(caller(1_000), sts.Participant{}))
	socket.send(`{"type":"session.output_audio.delta","delta":"` + audible(200) + `"}`)
	for event := range session.Events() {
		if _, ok := event.(sts.ResponseComplete); ok {
			break
		}
	}
	s.Require().NoError(session.ProcessAudio(caller(2_000), sts.Participant{}))
	s.closed(session, recorder, s.spentAsStored(customer, 2))

	rows := s.rows(customer)
	s.Require().Len(rows, 2, "the reply and the seconds, and no row of the audio after the reply")
	var reply, seconds store.Request
	for _, row := range rows {
		if row.Meters[pricing.SessionSeconds] != 0 {
			seconds = row
		} else {
			reply = row
		}
	}
	tenSeconds := s.priced(routing.STS, "openai/gpt-live-1", pricing.Quantities{pricing.SessionSeconds: 10})
	s.Equal(tenSeconds, seconds.CostMicros, "10 s at gpt-live-1's rate")
	s.Zero(reply.CostMicros, "the reply is given away, so it costs nothing on the row")
	s.Zero(reply.OutputCostMicros)
	s.False(reply.Billable)
	s.EqualValues(1_000, reply.AudioMs)
	s.Zero(reply.BaseCostMicros, "the vendor's cost is on the seconds, not counted again here")

	spent, err := s.store.Spend.Since(s.ctx, customer, since)
	s.Require().NoError(err)
	s.Equal(tenSeconds, spent, "a budget sees only the seconds")
	used, err := s.store.Calls.Usage(s.ctx, customer, agentID, "", since, nil)
	s.Require().NoError(err)
	s.Equal(tenSeconds, used.CostMicros, "the call's cost is only the seconds")
	s.Equal(tenSeconds, s.spent(routing.STS, customer))
}

// TestAGPTLiveCallHungUpBeforeItsLastReportIsBilledItsSeconds: the caller hangs up a second
// into a reply and the vendor never answers session.close, as on staging, so no report ever
// says how long the session was open. The router's own clock bills it, marked estimated.
func (s *MeteringSuite) TestAGPTLiveCallHungUpBeforeItsLastReportIsBilledItsSeconds() {
	socket := s.vendorSocket("", map[string]string{
		"session.start": `{"type":"session.started","session":{"id":"sess_1","model":"gpt-live-1"}}`,
	})
	provider, err := openailive.New(openailive.Options{
		APIKey: "k", Model: "gpt-live-1", URL: socket.url(), HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "openai/gpt-live-1")
	<-socket.open

	socket.send(`{"type":"session.output_audio.delta","delta":"` + audible(200) + `"}`)
	time.Sleep(time.Second)
	opened := time.Since(session.openedAt)
	s.closed(session, recorder)
	open := time.Since(session.openedAt)

	var seconds []store.Request
	for _, row := range s.rows(customer) {
		if row.Meters[pricing.SessionSeconds] != 0 {
			seconds = append(seconds, row)
		}
	}
	s.Require().Len(seconds, 1, "the seconds nobody reported are one row")
	billed := seconds[0].Meters[pricing.SessionSeconds]
	s.GreaterOrEqual(billed, int64(math.Round(opened.Seconds())+1), "the second of the reply and the wait for the close")
	s.LessOrEqual(billed, int64(math.Round(open.Seconds())))
	s.Equal("true", seconds[0].Attributes[routing.AttributeUsageEstimated])
	s.True(seconds[0].Billable)
	s.Equal(s.priced(routing.STS, "openai/gpt-live-1", pricing.Quantities{pricing.SessionSeconds: billed}), seconds[0].CostMicros)
	s.requireAttributed(seconds[0])
}

// TestAGPTLiveReportAheadOfTheClockLeavesNothingUnreported: the vendor's 13 s are more than the
// router's clock counted, so a session ending without session.closed bills only those.
func (s *MeteringSuite) TestAGPTLiveReportAheadOfTheClockLeavesNothingUnreported() {
	socket := s.vendorSocket("", map[string]string{
		"session.start": `{"type":"session.started","session":{"id":"sess_1","model":"gpt-live-1"}}`,
	})
	provider, err := openailive.New(openailive.Options{
		APIKey: "k", Model: "gpt-live-1", URL: socket.url(), HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "openai/gpt-live-1")
	<-socket.open

	socket.send(`{"type":"session.usage.updated","usage":{"seconds":13.0}}`)
	s.Require().Eventually(func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.billedSeconds == 13
	}, 5*time.Second, 20*time.Millisecond)
	s.closed(session, recorder)

	var billed []int64
	for _, row := range s.rows(customer) {
		if n := row.Meters[pricing.SessionSeconds]; n != 0 {
			billed = append(billed, n)
			s.Empty(row.Attributes[routing.AttributeUsageEstimated], "the vendor's count")
		}
	}
	s.Equal([]int64{13}, billed)
}

// TestFishRealtimeBillsTheSecondsItsSessionWasOpenAndNotItsTokens: Fish reports the tokens of
// a reply (the usage here is realtime-1-mini's own, 2026-12-14) and bills none of them, and
// reports no seconds, which are the bill. The provider counts them from the session's opening
// to its close, the last one rounded up, so nothing is left for the router's clock to estimate.
func (s *MeteringSuite) TestFishRealtimeBillsTheSecondsItsSessionWasOpenAndNotItsTokens() {
	socket := s.vendorSocket(`{"type":"session.created","session":{"id":"sess_1"}}`, map[string]string{
		"session.update": `{"type":"session.updated","session":{"id":"sess_1"}}`,
	})
	provider, err := openairealtime.New(openairealtime.Options{
		Vendor: openairealtime.Fish, APIKey: "k", URL: socket.url(), HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "fish/realtime-1-mini")
	<-socket.open

	socket.send(`{"type":"response.created","response":{"id":"resp_1"}}`)
	socket.send(`{"type":"response.done","response":{"id":"resp_1","status":"completed",` +
		`"usage":{"total_tokens":223,"input_tokens":137,"output_tokens":86}}}`)
	for event := range session.Events() {
		if _, ok := event.(sts.ResponseComplete); ok {
			break
		}
	}
	time.Sleep(1100 * time.Millisecond)
	opened := time.Since(session.openedAt)
	s.closed(session, recorder, s.spentAsStored(customer, 2))
	open := time.Since(session.openedAt)

	var billed, total int64
	for _, row := range s.rows(customer) {
		billed += row.Meters[pricing.SessionSeconds]
		total += row.CostMicros
		s.Empty(row.Attributes[routing.AttributeUsageEstimated], "the provider's count, not the router's clock")
		s.requireAttributed(row)
	}
	s.GreaterOrEqual(billed, int64(math.Ceil(opened.Seconds())), "every second begun before the close")
	s.LessOrEqual(billed, int64(math.Ceil(open.Seconds())))
	s.Equal(s.priced(routing.STS, "fish/realtime-1-mini", pricing.Quantities{pricing.SessionSeconds: billed}), total,
		"the seconds at $1.20 an hour, and nothing for the reply's tokens")
	s.Positive(total)
	s.Equal(total, s.spent(routing.STS, customer))
}

// TestMuseBillsItsSecondsAndEachStepOfItsBackendAsMetas: Meta's voice is billed by the
// second it is open, and the Muse text model it hands a tool call to by the tokens of each
// step, as a row of the meta provider's model rather than one under the voice's own name,
// which nothing prices.
func (s *MeteringSuite) TestMuseBillsItsSecondsAndEachStepOfItsBackendAsMetas() {
	step := func(input, cached, output, reasoning int) string {
		raw, _ := json.Marshal(map[string]any{"type": "delegation.response.done", "event_id": "e", "message": map[string]any{
			"type": "delegation.response.done", "delegation_id": "dlg_1", "status": "completed",
			"usage": map[string]any{
				"input_tokens": input, "input_tokens_details": map[string]any{"cached_tokens": cached, "cache_write_tokens": 0},
				"output_tokens": output, "output_tokens_details": map[string]any{"reasoning_tokens": reasoning},
				"total_tokens": input + output,
			},
		}})
		return string(raw)
	}
	socket := s.vendorSocket(`{"type":"session.created","event_id":"e","message":{"type":"session.created",`+
		`"session":{"audio":{"output":{"voice":"jade"}}}}}`, nil)
	provider, err := muse.New(muse.Options{
		APIKey: "k", URL: socket.url(), Tools: []llm.Tool{{Name: "get_weather"}}, HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "muse/muse-realtime-voice-1.0")
	<-socket.open

	socket.send(step(781, 628, 119, 55))
	socket.send(step(980, 756, 58, 0))
	time.Sleep(1100 * time.Millisecond)
	opened := time.Since(session.openedAt)
	s.closed(session, recorder, s.spentAsStored(customer, 3))
	open := time.Since(session.openedAt)

	var seconds, backends []store.Request
	for _, row := range s.rows(customer) {
		s.requireAttributed(row)
		if row.Modality == string(routing.LLM) {
			backends = append(backends, row)
			continue
		}
		seconds = append(seconds, row)
	}

	s.Require().Len(seconds, 1)
	billed := seconds[0].Meters[pricing.SessionSeconds]
	s.GreaterOrEqual(billed, int64(math.Ceil(opened.Seconds())), "every second begun before the close")
	s.LessOrEqual(billed, int64(math.Ceil(open.Seconds())))
	s.Equal(s.priced(routing.STS, "muse/muse-realtime-voice-1.0", pricing.Quantities{pricing.SessionSeconds: billed}), seconds[0].CostMicros,
		"$1.20 an hour")

	s.Require().Len(backends, 2, "one row a step")
	for _, row := range backends {
		s.Equal(muse.BackendProvider, row.Provider)
		s.Equal(muse.DefaultBackend, row.Model)
		s.Equal(session.id, row.Attributes[parentSession])
	}
	first := s.priced(routing.LLM, "meta/muse-spark-1.3", pricing.Quantities{
		pricing.InputTokens: 781 - 628, pricing.CachedInputTokens: 628, pricing.OutputTokens: 119,
	})
	s.Positive(first)
	s.Equal(first, backends[0].CostMicros, "priced as meta's muse-spark-1.3")
	s.EqualValues(980, backends[1].InputTokens)
	s.Equal(first+backends[1].CostMicros, s.spent(routing.LLM, customer))
}

// TestGeminiLiveDuplexBillsAudioAndVideoSecondsPlusThinkingTokens exercises the real
// geminilive adapter through stsrouter.Session: audio-only seconds bill at $0.09/min,
// sending a video frame transitions subsequent seconds to $0.105/min, and thinking tokens
// bill once via TokenUsage ($1.50/$0.075/$7.50 per 1M) while ResponseComplete stays free.
func (s *MeteringSuite) TestGeminiLiveDuplexBillsAudioAndVideoSecondsPlusThinkingTokens() {
	socket := s.vendorSocket("", map[string]string{
		"interaction.create":   `{"event_type":"interaction.created","interaction_id":"int_1"}`,
		"interaction.complete": `{"event_type":"interaction.completed","usage":{"total_input_tokens":2000,"total_cached_tokens":1000,"total_output_tokens":300,"total_thought_tokens":200}}`,
	})
	provider, err := geminilive.New(geminilive.Options{
		APIKey:           "k",
		URL:              socket.url(),
		HandshakeTimeout: 5 * time.Second,
		ReplyGap:         40 * time.Millisecond,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "gemini/gemini-live-duplex-1")
	<-socket.open

	// One spoken reply with thinking tokens during the audio-only phase.
	pcm := make([]byte, 960)
	for i := 0; i < len(pcm); i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:], 2000)
	}
	socket.send(`{"event_type":"output.audio.append","data":"` + base64.StdEncoding.EncodeToString(pcm) + `"}`)
	socket.send(`{"event_type":"usage_update","total_input_tokens":1000,"total_cached_tokens":400,"total_output_tokens":150,"total_thought_tokens":50}`)
	socket.send(`{"event_type":"interaction.status_update","status":"idle"}`)
	for event := range session.Events() {
		if _, ok := event.(sts.ResponseComplete); ok {
			break
		}
	}

	// Stay audio-only past 1 second so the pre-video audio seconds flush distinctly, then
	// send a video frame and stay open past another second so video seconds bill distinctly.
	time.Sleep(1100 * time.Millisecond)
	s.Require().NoError(session.SendFrame(llm.ImagePart{Data: []byte{0xff, 0xd8, 0xff}, MIME: "image/jpeg"}))
	time.Sleep(1100 * time.Millisecond)
	s.closed(session, recorder, s.spentAsStored(customer, 5))

	var audioSecs, videoSecs, tokenRows, replyRows, total int64
	var freshIn, cachedIn, outTokens int64
	for _, row := range s.rows(customer) {
		total += row.CostMicros
		s.requireAttributed(row)
		if secs := row.Meters[pricing.SessionSeconds]; secs > 0 {
			if row.Attributes["video"] == "true" {
				videoSecs += secs
			} else {
				audioSecs += secs
			}
			continue
		}
		if row.Attributes[parentSession] == session.id {
			tokenRows++
			freshIn += row.InputTokens - row.CachedInputTokens
			cachedIn += row.CachedInputTokens
			outTokens += row.OutputTokens
			continue
		}
		// Reply rows carry timing only and must never double-bill.
		replyRows++
		s.Zero(row.CostMicros, "ResponseComplete row must remain free for session-billed duplex")
		s.Positive(row.InputTokens, "the reply keeps its tokens")
		s.Zero(row.BaseCostMicros, "the token rows carry the vendor's cost of the reply's tokens")
		s.Empty(row.Attributes[routing.AttributeFreeCostMicros], "not given away; billed on the token rows")
	}

	s.Positive(audioSecs, "audio-only seconds before the first video frame must bill at the audio rate")
	s.Positive(videoSecs, "seconds after SendFrame must bill at the audio+video rate")
	s.EqualValues(1, replyRows)
	s.EqualValues(2, tokenRows, "one row for usage_update and one row for the interaction.completed delta")
	s.EqualValues(1000, freshIn)
	s.EqualValues(1000, cachedIn)
	s.EqualValues(500, outTokens)

	want := s.priced(routing.STS, "gemini/gemini-live-duplex-1", pricing.Quantities{pricing.SessionSeconds: audioSecs}) +
		s.pricedWith(routing.STS, "gemini/gemini-live-duplex-1", map[string]string{"video": "true"}, pricing.Quantities{pricing.SessionSeconds: videoSecs}) +
		s.priced(routing.STS, "gemini/gemini-live-duplex-1", pricing.Quantities{
			pricing.InputTokens:       freshIn,
			pricing.CachedInputTokens: cachedIn,
			pricing.OutputTokens:      outTokens,
		})
	s.InDelta(want, total, 2, "sum of audio seconds, video seconds, and thinking tokens")
	s.Equal(total, s.spent(routing.STS, customer))
}

// TestXAIVoiceBillsTheAudioXAICountsAndTypedTurns plays back a recorded push-to-talk session
// on grok-voice-3.0: billable_audio_seconds at 2, 7, 9, 11 and 13 over five replies, a typed
// turn before the first, third and fifth, and a tool's result before the fourth. The caller
// speaks once more after the last reply and hangs up.
func (s *MeteringSuite) TestXAIVoiceBillsTheAudioXAICountsAndTypedTurns() {
	socket := s.vendorSocket(`{"type":"session.created","session":{"id":"sess_1"}}`, map[string]string{
		"session.update": `{"type":"session.updated","session":{"id":"sess_1"}}`,
	})
	provider, err := openairealtime.New(openairealtime.Options{
		Vendor: openairealtime.XAI, APIKey: "k", URL: socket.url(), Model: "grok-voice-3.0", HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	health := s.health(routing.STS, "xai", "grok-voice-3.0")
	session, recorder, customer := s.session(provider, "xai/grok-voice-3.0")
	<-socket.open

	reply := func(id string, billable int) {
		socket.send(`{"type":"response.created","response":{"id":"` + id + `"}}`)
		socket.send(`{"type":"response.done","response":{"id":"` + id + `","status":"completed",` +
			`"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}},` +
			`"usage":{"output_audio_seconds":2.24,"billable_audio_seconds":` + strconv.Itoa(billable) + `}}`)
		for event := range session.Events() {
			if complete, ok := event.(sts.ResponseComplete); ok && complete.ResponseID == id {
				return
			}
		}
		s.FailNow("the session closed before " + id + " settled")
	}
	caller := sts.PcmData{Samples: make([]int16, sts.InputSampleRate), SampleRate: sts.InputSampleRate, Channels: 1}

	s.Require().NoError(session.SendText("What is the capital of France?", sts.Participant{}))
	reply("resp_1", 2)
	s.Require().NoError(session.ProcessAudio(caller, sts.Participant{}))
	reply("resp_2", 7)
	s.Require().NoError(session.SendText("And of Italy?", sts.Participant{}))
	reply("resp_3", 9)
	s.Require().NoError(session.Answer("call_1", `{"temperature_c":17}`, nil))
	s.Require().NoError(session.ProcessAudio(caller, sts.Participant{}))
	reply("resp_4", 11)
	s.Require().NoError(session.SendText("Thanks.", sts.Participant{}))
	reply("resp_5", 13)
	s.Require().NoError(session.ProcessAudio(sts.PcmData{Samples: make([]int16, sts.InputSampleRate*3/2), SampleRate: sts.InputSampleRate, Channels: 1}, sts.Participant{}))
	s.closed(session, recorder, s.spentAsStored(customer, 6), s.healthIs(routing.STS, "xai", "grok-voice-3.0", health+5))

	rows := s.rows(customer)
	s.Require().Len(rows, 6)
	var audio, messages, costs []int64
	var total int64
	for _, row := range rows {
		audio = append(audio, row.AudioMs)
		messages = append(messages, row.Meters[pricing.Messages])
		costs = append(costs, row.CostMicros)
		total += row.CostMicros
		s.Equal(session.id, row.OperationID)
	}
	s.Equal([]int64{2_000, 5_000, 2_000, 2_000, 2_000, 1_500}, audio,
		"the growth in what xAI bills, and the caller's audio after the last reply")
	s.Equal([]int64{1, 0, 1, 0, 1, 0}, messages, "the typed turns, and not the tool's result")
	var priced []int64
	var sum int64
	for i := range rows {
		cost := s.priced(routing.STS, "xai/grok-voice-3.0", pricing.Quantities{pricing.AudioMs: audio[i], pricing.Messages: messages[i]})
		priced, sum = append(priced, cost), sum+cost
	}
	s.Equal(priced, costs, "the audio and the typed turns at grok-voice-3.0's rates")
	s.Equal(sum, total)
	s.Equal(map[string]string{routing.AttributeMeasuredBy: routing.MeasuredByRouter}, rows[5].Attributes, "no event reported the last row")
	s.Equal(health+5, s.health(routing.STS, "xai", "grok-voice-3.0"), "the replies measure the voice and the last row does not")
	s.Equal(sum, s.spent(routing.STS, customer))
}

// xaiSession is a grok-voice-3.0 session over a socket replaying xAI.
type xaiSession struct {
	*Session
	socket   *vendorSocket
	recorder *routing.Recorder
	customer string
}

func (s *MeteringSuite) xai() xaiSession {
	socket := s.vendorSocket(`{"type":"session.created","session":{"id":"sess_1"}}`, map[string]string{
		"session.update": `{"type":"session.updated","session":{"id":"sess_1"}}`,
	})
	provider, err := openairealtime.New(openairealtime.Options{
		Vendor: openairealtime.XAI, APIKey: "k", URL: socket.url(), Model: "grok-voice-3.0", HandshakeTimeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "xai/grok-voice-3.0")
	<-socket.open
	return xaiSession{Session: session, socket: socket, recorder: recorder, customer: customer}
}

// created opens a reply, and done settles one at xAI's running total of billable seconds.
func (x xaiSession) created(id string) {
	x.socket.send(`{"type":"response.created","response":{"id":"` + id + `"}}`)
}

func (x xaiSession) done(id string, billable int) {
	x.socket.send(`{"type":"response.done","response":{"id":"` + id + `","status":"completed",` +
		`"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}},` +
		`"usage":{"output_audio_seconds":2.24,"billable_audio_seconds":` + strconv.Itoa(billable) + `}}`)
}

// settled waits for the session to pass on the reply's completion.
func (s *MeteringSuite) settledReply(session *Session, id string) {
	for event := range session.Events() {
		if complete, ok := event.(sts.ResponseComplete); ok && complete.ResponseID == id {
			return
		}
	}
	s.FailNow("the session closed before " + id + " settled")
}

// startedReply waits for the session to pass on the reply's start, so the reply is open in it.
func (s *MeteringSuite) startedReply(session *Session, id string) {
	for event := range session.Events() {
		if started, ok := event.(sts.ResponseStarted); ok && started.ResponseID == id {
			return
		}
	}
	s.FailNow("the session closed before " + id + " started")
}

// audioOf is the audio each of the customer's rows bills, in the order they were written.
func (s *MeteringSuite) audioOf(customer string) []int64 {
	var audio []int64
	for _, row := range s.rows(customer) {
		audio = append(audio, row.AudioMs)
	}
	return audio
}

// TestAnXAIReplyCutOffBeforeItWasCountedBillsItsAudioOnce: the second reply is opened and
// superseded by a third before xAI counts it, and the fourth is open when the caller hangs up.
// No done ever comes for the second, so it settles at the hang-up, before the fourth. The audio
// the second covered is in xAI's count at the third, and the caller's audio during the fourth
// is billed by the session's last row, each once.
func (s *MeteringSuite) TestAnXAIReplyCutOffBeforeItWasCountedBillsItsAudioOnce() {
	session := s.xai()
	second := sts.PcmData{Samples: make([]int16, sts.InputSampleRate), SampleRate: sts.InputSampleRate, Channels: 1}

	session.created("resp_1")
	session.done("resp_1", 2)
	s.settledReply(session.Session, "resp_1")
	s.Require().NoError(session.ProcessAudio(second, sts.Participant{}))
	session.created("resp_2")
	session.created("resp_3")
	session.done("resp_3", 9)
	s.settledReply(session.Session, "resp_3")
	session.created("resp_4")
	// The socket is read on its own goroutine: hanging up before it reads the fourth's
	// creation leaves no fourth reply open to be cut off.
	s.startedReply(session.Session, "resp_4")
	s.Require().NoError(session.ProcessAudio(second, sts.Participant{}))
	s.closed(session.Session, session.recorder)

	s.Equal([]int64{2_000, 7_000, 0, 0, 1_000}, s.audioOf(session.customer),
		"the cut-off replies bill no audio, xAI's count at the third covers the second, and the last row the hang-up")
}

// counter is a router counter's value for the speech-to-speech item, with the labels given.
func counter(name, provider, model string, labels ...string) float64 {
	families, _ := prometheus.DefaultGatherer.Gather()
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			found := map[string]string{}
			for _, label := range metric.GetLabel() {
				found[label.GetName()] = label.GetValue()
			}
			matches := found["modality"] == "sts" && found["provider"] == provider && found["model"] == model
			for i := 0; i+1 < len(labels); i += 2 {
				matches = matches && found[labels[i]] == labels[i+1]
			}
			if matches {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// TestACountedXAIReplyIsNotEstimated: xAI counts a reply that streamed a second of speech by
// its billable audio alone, with no tokens. The row bills that audio, carries no tokens and is
// not estimated, so no usage alert is raised for it.
func (s *MeteringSuite) TestACountedXAIReplyIsNotEstimated() {
	session := s.xai()
	estimated := counter("router_usage_estimated_total", "xai", "grok-voice-3.0", "reason", "missing")
	missing := counter("router_usage_missing_total", "xai", "grok-voice-3.0")

	session.created("resp_1")
	session.socket.send(`{"type":"response.output_audio.delta","response_id":"resp_1","item_id":"item_1","delta":"` +
		base64.StdEncoding.EncodeToString(make([]byte, 24_000*2)) + `"}`)
	session.done("resp_1", 2)
	s.settledReply(session.Session, "resp_1")
	s.closed(session.Session, session.recorder)

	rows := s.rows(session.customer)
	s.Require().NotEmpty(rows)
	s.EqualValues(2_000, rows[0].AudioMs, "the growth in what xAI bills")
	s.Zero(rows[0].OutputTokens)
	s.Empty(rows[0].Attributes[routing.AttributeUsageEstimated])
	s.Equal(estimated, counter("router_usage_estimated_total", "xai", "grok-voice-3.0", "reason", "missing"))
	s.Equal(missing, counter("router_usage_missing_total", "xai", "grok-voice-3.0"))
}

// TestTheSpeechOfAReplyHungUpOnBeforeXAICountedItIsBilledByTheLastRow: the caller hangs up a
// second into the second reply, and xAI never answers the cancel. The reply is one row with no
// tokens, and the second of speech it sent, which xAI bills, is billed by the session's last row.
func (s *MeteringSuite) TestTheSpeechOfAReplyHungUpOnBeforeXAICountedItIsBilledByTheLastRow() {
	session := s.xai()
	missing := counter("router_usage_missing_total", "xai", "grok-voice-3.0")

	session.created("resp_1")
	session.done("resp_1", 2)
	s.settledReply(session.Session, "resp_1")
	session.created("resp_2")
	session.socket.send(`{"type":"response.output_audio.delta","response_id":"resp_2","item_id":"item_2","delta":"` +
		base64.StdEncoding.EncodeToString(make([]byte, 24_000*2)) + `"}`)
	for event := range session.Events() {
		if _, ok := event.(sts.AudioChunk); ok {
			break
		}
	}
	s.closed(session.Session, session.recorder)

	rows := s.rows(session.customer)
	s.Require().Len(rows, 3, "one row a reply, the one hung up on too, then the session's last")
	hungUp := rows[1]
	s.Zero(hungUp.OutputTokens, "xAI reports no tokens, so none are estimated")
	s.Empty(hungUp.Attributes[routing.AttributeUsageEstimated])
	s.Equal([]int64{2_000, 0, 1_000}, s.audioOf(session.customer), "the speech it sent is billed once, by the last row")
	s.Positive(rows[2].CostMicros)
	s.Equal(missing, counter("router_usage_missing_total", "xai", "grok-voice-3.0"))
}

// TestAStrayXAIReportLeavesItsGrowthToTheNextReply: a response.done with no reply open
// settles nothing, so the growth it reports is billed by the next reply that settles.
func (s *MeteringSuite) TestAStrayXAIReportLeavesItsGrowthToTheNextReply() {
	session := s.xai()

	session.created("resp_1")
	session.done("resp_1", 2)
	s.settledReply(session.Session, "resp_1")
	session.done("resp_stray", 7)
	session.created("resp_2")
	session.done("resp_2", 9)
	s.settledReply(session.Session, "resp_2")
	s.closed(session.Session, session.recorder)

	s.Equal([]int64{2_000, 7_000}, s.audioOf(session.customer), "the stray report's growth is billed by the reply after it")
}

// unpriced is how many rows of that speech-to-speech item were billable and had no price.
func unpriced(provider, model string) float64 {
	families, _ := prometheus.DefaultGatherer.Gather()
	for _, family := range families {
		if family.GetName() != "router_usage_unpriced_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			found := map[string]string{}
			for _, label := range metric.GetLabel() {
				found[label.GetName()] = label.GetValue()
			}
			if found["modality"] == "sts" && found["provider"] == provider && found["model"] == model {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// TestATranscriberBilledByTheSecondIsPricedByItsAudio: whisper-1 reports the seconds it heard
// rather than tokens, and the turn is a row of its audio at whisper-1's rate.
func (s *MeteringSuite) TestATranscriberBilledByTheSecondIsPricedByItsAudio() {
	socket := s.vendorSocket(`{"type":"session.created","session":{"id":"sess_1"}}`, map[string]string{
		"session.update": `{"type":"session.updated","session":{"id":"sess_1"}}`,
	})
	provider, err := openairealtime.New(openairealtime.Options{
		Vendor: openairealtime.OpenAI, APIKey: "k", URL: socket.url(), Model: "gpt-realtime-2.1", InputTranscript: true,
		TranscriptionModel: "whisper-1", HandshakeTimeout: 5 * time.Second, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	before := unpriced("openai", "whisper-1")
	session, recorder, customer := s.session(provider, "openai/gpt-realtime-2.1")
	<-socket.open

	socket.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"item_1",` +
		`"transcript":"Hello.","usage":{"type":"duration","seconds":2.4}}`)
	for event := range session.Events() {
		if heard, ok := event.(sts.InputTranscript); ok && heard.Text == "Hello." {
			break
		}
	}
	s.closed(session, recorder)

	rows := s.rows(customer)
	s.Require().Len(rows, 1)
	s.Equal("whisper-1", rows[0].Model)
	s.EqualValues(2_400, rows[0].AudioMs)
	s.True(rows[0].Billable)
	s.Equal(s.priced(routing.STS, "openai/whisper-1", pricing.Quantities{pricing.AudioMs: 2_400}), rows[0].CostMicros)
	s.Positive(rows[0].CostMicros)
	s.Equal(before, unpriced("openai", "whisper-1"))
}

// TestRealtimeTranscriptionIsItsOwnRow plays back OpenAI writing down two caller turns, the
// first reported twice, each 33 audio tokens in and 16 text out.
func (s *MeteringSuite) TestRealtimeTranscriptionIsItsOwnRow() {
	socket := s.vendorSocket(`{"type":"session.created","session":{"id":"sess_1"}}`, map[string]string{
		"session.update": `{"type":"session.updated","session":{"id":"sess_1"}}`,
	})
	provider, err := openairealtime.New(openairealtime.Options{
		Vendor: openairealtime.OpenAI, APIKey: "k", URL: socket.url(), Model: "gpt-realtime-2.1", InputTranscript: true,
		HandshakeTimeout: 5 * time.Second, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.Require().NoError(err)
	session, recorder, customer := s.session(provider, "openai/gpt-realtime-2.1")
	<-socket.open

	transcribed := func(item, text string) {
		socket.send(`{"type":"conversation.item.input_audio_transcription.completed","item_id":"` + item +
			`","transcript":"` + text + `","usage":{"type":"tokens","input_tokens":33,` +
			`"input_token_details":{"audio_tokens":33,"text_tokens":0},"output_tokens":16,"total_tokens":49}}`)
		for event := range session.Events() {
			if heard, ok := event.(sts.InputTranscript); ok && heard.Text == text {
				return
			}
		}
		s.FailNow("the session closed before the caller was heard")
	}
	transcribed("item_1", "What is the weather in Turin?")
	transcribed("item_1", "What is the weather in Turin?")
	transcribed("item_2", "And tomorrow?")
	s.closed(session, recorder)

	rows := s.rows(customer)
	s.Require().Len(rows, 2, "one row per caller turn, however often it is reported")
	for _, row := range rows {
		s.Equal("gpt-4o-mini-transcribe", row.Model)
		s.Equal(string(routing.STS), row.Modality)
		s.Equal(pricing.Quantities{pricing.InputAudioTokens: 33, pricing.OutputTextTokens: 16}, row.Meters)
		s.Equal(s.priced(routing.STS, "openai/gpt-4o-mini-transcribe", row.Meters), row.CostMicros)
		s.Equal(map[string]string{parentSession: session.id}, row.Attributes)
		s.requireAttributed(row)
	}
}
