package audiofloor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"github.com/thesyncim/gopus"
	"github.com/thesyncim/gopus/container/ogg"

	"github.com/GetStream/Vision-Agents/acceleration/internal/audio"
	"github.com/GetStream/Vision-Agents/acceleration/internal/config"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// testInfo is /v1/info as a server publishes it: the measured frontier of a checkpoint, and
// presets naming its points.
const testInfo = `{"template":"t","end_of_turn":{"first_check_ms":200,"first_pause_logit":0.5,"interval_ms":300,"cap_ms":2500,` +
	`"default":"safe","presets":{"safe":1100,"fast":500},"frontier":[` + testFrontier + `]}}`

// testFrontier is that checkpoint's frontier: its 500 ms point fails the dictation guard, and
// its 1400 ms point ends a turn on two checks in a row.
const testFrontier = `{"max_wait_ms":500,"bars":[{"from_ms":0,"bar":0.8},{"from_ms":500,"bar":0.3}],"checks_in_a_row":1,` +
	`"measured":{"cut_ins":0.1451,"answer_ms_median":500,"answer_ms_p90":800,"dictation_pauses_cut":0.16,"slow_counts_cut":9,"slow_counts":9,"dictation_guard":false}},` +
	`{"max_wait_ms":1100,"bars":[{"from_ms":0,"bar":0.995},{"from_ms":1100,"bar":0.2}],"checks_in_a_row":1,` +
	`"measured":{"cut_ins":0.0454,"answer_ms_median":1100,"answer_ms_p90":1100,"dictation_pauses_cut":0.1257,"slow_counts_cut":0,"slow_counts":9,"dictation_guard":true}},` +
	`{"max_wait_ms":1400,"bars":[{"from_ms":0,"bar":0.99},{"from_ms":1100,"bar":0.2}],"checks_in_a_row":2,` +
	`"measured":{"cut_ins":0.0307,"answer_ms_median":1400,"answer_ms_p90":1400,"dictation_pauses_cut":0.1057,"slow_counts_cut":0,"slow_counts":9,"dictation_guard":true}}`

// fakeServer answers as a chorus-asr server does, with what a test sets.
type fakeServer struct {
	mu         sync.Mutex
	registered []agentJSON
	known      map[string]bool
	infos      int
	turns      []Turn
	audio [][]byte
	types []string
	// refuse is the status /v1/agents answers an agent with tools, fail has /v1/decide
	// answer 500, info is /v1/info's body, and noPolicy has /v1/info answer 501, as a
	// server started without a policy for its model does.
	refuse   int
	fail     bool
	info     string
	noPolicy bool
	// failDecide has every decision fail, failingDecides the next that many (with failWith, or
	// 500 when zero, and optional retryAfter header).
	failDecide     bool
	failingDecides int
	failWith       int
	retryAfter     string
	// decidesAt is when each decision was asked for, answered or not.
	decidesAt []time.Time
	// decideAfter is how long a decision takes.
	decideAfter time.Duration
	// decideGate, when set, holds the next decision until it is closed, and decideHeld counts
	// the decisions that waited at it.
	decideGate chan struct{}
	decideHeld int
	// unfinishedAfter is how long a decision about words still coming, a check over the
	// agent, takes on top of decideAfter.
	unfinishedAfter time.Duration
	// withWords counts decisions that unexpectedly asked for ?transcript=true, and agents the
	// agents each decision was about.
	withWords int
	agents    []string
	decision  string
	// speakingDecision, when set, answers a check at a pause over the agent (speaking), and
	// unfinishedDecision one over the agent without a pause (unfinished), in place of decision.
	speakingDecision, unfinishedDecision string
	// unknown has every decision answer 404, as a replica behind the address that was never
	// told the agent does, however often another is told; deadlines are the TimeoutHeader of
	// each decision asked for.
	unknown          bool
	deadlines        []string
	sessions         []string
	hasSessionHeader []bool
	turnRaw          [][]byte
}

// requests is how many decisions the server was asked for.
func (f *fakeServer) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.audio)
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/v1/info":
		f.infos++
		if f.noPolicy {
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = w.Write([]byte(`{"error":"no policy for this model"}`))
			return
		}
		_, _ = w.Write([]byte(f.info))
	case "/v1/agents":
		var spec agentJSON
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &spec)
		f.registered = append(f.registered, spec)
		if f.refuse != 0 && len(spec.Tools) > 0 {
			w.WriteHeader(f.refuse)
			_, _ = w.Write([]byte(`{"error":"floor: 22 tools, and an agent can have 21"}`))
			return
		}
		id := fmt.Sprintf("agent-%d", len(f.registered))
		f.known[id] = true
		_ = json.NewEncoder(w).Encode(map[string]string{"agent": id})
	case "/v1/decide":
		f.decidesAt = append(f.decidesAt, time.Now())
		f.deadlines = append(f.deadlines, r.Header.Get(TimeoutHeader))
		_, hasSession := r.Header[SessionHeader]
		f.hasSessionHeader = append(f.hasSessionHeader, hasSession)
		f.sessions = append(f.sessions, r.Header.Get(SessionHeader))
		if f.fail || f.failDecide || f.failingDecides > 0 {
			if f.failingDecides > 0 {
				f.failingDecides--
			}
			if f.retryAfter != "" {
				w.Header().Set("Retry-After", f.retryAfter)
			}
			status := cmp.Or(f.failWith, http.StatusInternalServerError)
			w.WriteHeader(status)
			return
		}
		if f.unknown || !f.known[r.URL.Query().Get("agent")] {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"this server doesn't know that agent: register it with POST /v1/agents"}`))
			return
		}
		parts, types, ok := formParts(r, "turn", "audio")
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var turn Turn
		_ = json.Unmarshal(parts[0], &turn)
		f.turnRaw = append(f.turnRaw, append([]byte(nil), parts[0]...))
		f.audio, f.types = append(f.audio, parts[1]), append(f.types, types[1])
		f.turns = append(f.turns, turn)
		f.agents = append(f.agents, r.URL.Query().Get("agent"))
		if after := f.decideAfter + map[bool]time.Duration{true: f.unfinishedAfter}[turn.Unfinished]; after > 0 {
			f.mu.Unlock()
			time.Sleep(after)
			f.mu.Lock()
		}
		if gate := f.decideGate; gate != nil {
			f.decideGate = nil
			f.decideHeld++
			f.mu.Unlock()
			<-gate
			f.mu.Lock()
		}
		decision := f.decision
		switch {
		case turn.Unfinished:
			decision = cmp.Or(f.unfinishedDecision, decision)
		case turn.Speaking:
			decision = cmp.Or(f.speakingDecision, decision)
		}
		if r.URL.Query().Get("transcript") == "true" {
			f.withWords++
		}
		_, _ = w.Write([]byte(decision + "\n"))
	}
}

// formParts reads r's multipart/form-data body, which must be the parts names, in that order
// and no others: each one's bytes and type.
func formParts(r *http.Request, names ...string) ([][]byte, []string, bool) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" {
		return nil, nil, false
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var parts [][]byte
	var types []string
	for _, name := range names {
		part, err := reader.NextPart()
		if err != nil || part.FormName() != name {
			return nil, nil, false
		}
		raw, err := io.ReadAll(part)
		if err != nil {
			return nil, nil, false
		}
		parts, types = append(parts, raw), append(types, part.Header.Get("Content-Type"))
	}
	if _, err := reader.NextPart(); err != io.EOF {
		return nil, nil, false
	}
	return parts, types, true
}

// serverSuite is a Client of a fake server.
type serverSuite struct {
	suite.Suite
	server *fakeServer
	client *Client
}

func (s *serverSuite) SetupTest() {
	s.server = &fakeServer{known: map[string]bool{}, info: testInfo,
		decision: `{"answer":"book","answer_probability":0.9,"p_eot":0.95,"options":[{"name":"book","p":0.9},{"name":"wait","p":0.05}],"decide_ms":12,"ruling":{"disposition":"respond","floor":"continue","tool":"book"}}`}
	srv := httptest.NewServer(s.server)
	s.T().Cleanup(srv.Close)
	s.client = New(srv.URL+"/", PCM, srv.Client())
}

// ClientSuite asks a fake server.
type ClientSuite struct{ serverSuite }

func TestClientSuite(t *testing.T) {
	suite.Run(t, new(ClientSuite))
}

var booking = Agent{Instructions: "Take bookings.", Tools: []llm.Tool{{Name: "book", Description: "Book it.", Parameters: map[string]any{"required": []any{"day"}}}}}

// some is a moment of audio.
var some = harness.Audio{Type: pcmType, Data: []byte{1, 0, 0xff, 0xff}, Duration: time.Millisecond / 8}

func (s *ClientSuite) TestAnAgentIsRegisteredOnceAndTheMomentGoesInTheBody() {
	for range 2 {
		got, err := s.client.Decide(context.Background(), booking, Turn{Speaker: caller, Speaking: true, Said: "Votre traversée à 8 h"}, some)
		s.Require().NoError(err)
		s.Equal(Ruling{Disposition: "respond", Floor: "continue", Tool: "book"}, *got.Ruling)
		s.InDelta(0.95, *got.PEOT, 1e-9)
	}
	s.Len(s.server.registered, 1)
	s.Equal([]any{"day"}, s.server.registered[0].Tools[0].Parameters["required"])
	s.Equal("Votre traversée à 8 h", s.server.turns[0].Said)
	s.Equal([]byte{1, 0, 0xff, 0xff}, s.server.audio[0])
	s.Equal("audio/pcm;rate=16000;channels=1;format=s16le", s.server.types[0])
}

// A gateway's address has a path of its own, and every route goes under it, with the key when
// there is one.
func TestEveryRequestGoesUnderTheAddressesPathWithTheKey(t *testing.T) {
	require.Nil(t, Open(config.Agent{}))
	const prefix = "/environments/production/sync"
	for _, key := range []string{"", "a-key"} {
		fake := &fakeServer{known: map[string]bool{}, info: testInfo, decision: `{"answer":"respond","p_eot":0.9,"options":[{"name":"respond","p":0.9}],"ruling":{"disposition":"respond","floor":"continue"}}`}
		var (
			mu     sync.Mutex
			routes []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, found := strings.CutPrefix(r.URL.Path, prefix)
			require.True(t, found, r.URL.Path)
			wantAuth := ""
			if key != "" {
				wantAuth = "Bearer " + key
			}
			require.Equal(t, wantAuth, r.Header.Get("Authorization"), route)
			mu.Lock()
			routes = append(routes, route)
			mu.Unlock()
			r.URL.Path = route
			fake.ServeHTTP(w, r)
		}))
		defer srv.Close()
		// Written with and without the slash an address may end in.
		for _, address := range []string{srv.URL + prefix, srv.URL + prefix + "/"} {
			routes = nil
			client := Open(config.Agent{AudioFloorURL: address, AudioFloorAudio: "pcm", AudioFloorAPIKey: key})
			_, err := client.PolicyNow(context.Background())
			require.NoError(t, err)
			_, err = client.Decide(context.Background(), booking, Turn{Speaker: caller}, some)
			require.NoError(t, err)
			require.Equal(t, []string{"/v1/info", "/v1/agents", "/v1/decide"}, routes)
		}
	}
}

// A gateway that turns the key away is the router's to fix, not a server that is down, and
// what it says, which is logged, doesn't carry the key, even when it quotes it.
func TestARefusedKeyIsMisconfiguredAndInNoError(t *testing.T) {
	const key = "a-key-to-keep-out-of-the-logs"
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no such key: " + r.Header.Get("Authorization")})
		}))
		defer srv.Close()
		client := New(srv.URL, PCM, srv.Client()).WithAPIKey(key)
		_, policy := client.PolicyNow(context.Background())
		_, decide := client.Decide(context.Background(), booking, Turn{Speaker: caller}, some)
		for name, err := range map[string]error{"policy": policy, "decide": decide} {
			require.Error(t, err, name)
			require.True(t, Misconfigured(err), "%s: %d is misconfigured", name, status)
			require.False(t, Unreachable(err), "%s: %d is not a server down", name, status)
			require.NotContains(t, fmt.Sprintf("%+v", err), key, name)
			require.Contains(t, err.Error(), "[key]", name)
		}
	}
}

func (s *ClientSuite) TestAChangedAgentIsRegisteredAgain() {
	for _, instructions := range []string{"One.", "One.", "Two."} {
		_, err := s.client.Decide(context.Background(), Agent{Instructions: instructions}, Turn{}, some)
		s.Require().NoError(err)
	}
	s.Len(s.server.registered, 2)
}

// infos is how many times the server was asked for its policy.
func (s *serverSuite) infos() int {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	return s.server.infos
}

// publish has the server publish another policy: the same, with default as its default.
func (s *serverSuite) publish(preset string) {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	s.server.info = strings.Replace(testInfo, `"default":"safe"`, `"default":"`+preset+`"`, 1)
}

// A restarted server has forgotten its agents, and may serve another model and policy: the
// policy is read again, in the background, and the last one read stands until then.
func (s *ClientSuite) TestARestartedServerIsAskedAgain() {
	_, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	_, err = s.client.Decide(context.Background(), booking, Turn{}, some)
	s.Require().NoError(err)
	s.server.mu.Lock()
	s.server.known = map[string]bool{}
	s.server.mu.Unlock()
	s.publish("fast")
	_, err = s.client.Decide(context.Background(), booking, Turn{}, some)
	s.Require().NoError(err)
	s.Len(s.server.registered, 2)
	s.Eventually(func() bool { return s.infos() == 2 }, 5*time.Second, time.Millisecond)
	s.Eventually(func() bool {
		policy, err := s.client.Policy(context.Background())
		return err == nil && policy.Default == "fast"
	}, 5*time.Second, time.Millisecond)
}

// A policy stands for policyTTL, and is then read again in the background: the call that
// finds it old gets the last one read, and the next the new one.
func (s *ClientSuite) TestAnOldPolicyIsReadAgainInTheBackground() {
	var skew atomic.Int64
	s.client.now = skewed(&skew)
	first, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.publish("fast")
	again, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.Equal(first.Default, again.Default, "stands within the TTL")
	s.Equal(1, s.infos())

	skew.Store(int64(policyTTL))
	old, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.Equal("safe", old.Default, "the last one read, while it is read again")
	s.Eventually(func() bool {
		policy, err := s.client.Policy(context.Background())
		return err == nil && policy.Default == "fast"
	}, 5*time.Second, time.Millisecond)
	s.Equal(2, s.infos(), "read again once")
}

// reading says the client is reading its policy again in the background.
func (s *ClientSuite) reading() bool {
	s.client.mu.Lock()
	defer s.client.mu.Unlock()
	return s.client.reading
}

// A read that fails leaves the last policy standing, and is tried again after policyRetry.
func (s *ClientSuite) TestAFailedReadLeavesTheLastPolicyStanding() {
	var skew atomic.Int64
	s.client.now = skewed(&skew)
	_, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.server.mu.Lock()
	s.server.info = `{"end_of_turn":{}}`
	s.server.mu.Unlock()
	skew.Store(int64(policyTTL))
	_, err = s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.Eventually(func() bool { return s.infos() == 2 }, 5*time.Second, time.Millisecond)
	// The server has answered; the client sets when to try again only once it has read the
	// answer, by its clock, so the clock waits for that.
	s.Eventually(func() bool { return !s.reading() }, 5*time.Second, time.Millisecond)
	policy, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.Equal("safe", policy.Default)
	s.Equal(2, s.infos(), "not before policyRetry")

	s.publish("fast")
	skew.Add(int64(policyRetry))
	_, err = s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.Eventually(func() bool {
		policy, err := s.client.Policy(context.Background())
		return err == nil && policy.Default == "fast"
	}, 5*time.Second, time.Millisecond)
}

// An agent with more tools than the model has answers for is refused, and isn't offered
// again until it changes. The server may have moved to another model to refuse it, so its
// policy is read again, in the background.
func (s *ClientSuite) TestARefusedAgentIsRefusedUntilItChanges() {
	_, err := s.client.Policy(context.Background())
	s.Require().NoError(err)
	s.server.refuse = http.StatusUnprocessableEntity
	for range 2 {
		_, err := s.client.Decide(context.Background(), booking, Turn{}, some)
		s.ErrorIs(err, ErrRefused)
		s.ErrorContains(err, "22 tools")
	}
	s.Len(s.server.registered, 1)
	_, err = s.client.Decide(context.Background(), Agent{Instructions: booking.Instructions}, Turn{}, some)
	s.Require().NoError(err)
	s.Eventually(func() bool { return s.infos() == 2 }, 5*time.Second, time.Millisecond)
}

func (s *ClientSuite) TestAServerWithoutAPolicyIsUnsupported() {
	s.server.refuse = http.StatusNotImplemented
	_, err := s.client.Decide(context.Background(), booking, Turn{}, some)
	s.ErrorIs(err, ErrUnsupported)
	const times = `"first_check_ms":200,"interval_ms":300,"cap_ms":2500`
	point := func(bars string) string {
		return `{"max_wait_ms":1100,"bars":` + bars + `,"checks_in_a_row":1,"measured":{"cut_ins":0.05,"answer_ms_median":1100,"answer_ms_p90":1100}}`
	}
	for _, info := range []string{
		`{"end_of_turn":{}}`,
		`{"end_of_turn":{` + times + `,"default":"a","presets":{"a":1100}}}`,
		`{"end_of_turn":{` + times + `,"default":"b","presets":{"a":1100},"frontier":[` + point(`[{"from_ms":0,"bar":0.9}]`) + `]}}`,
		`{"end_of_turn":{` + times + `,"default":"a","presets":{"a":1100,"b":900},"frontier":[` + point(`[{"from_ms":0,"bar":0.9}]`) + `]}}`,
		`{"end_of_turn":{` + times + `,"default":"a","presets":{"a":1100},"frontier":[` + point(`[{"from_ms":500,"bar":0.9}]`) + `]}}`,
		`{"end_of_turn":{` + times + `,"default":"a","presets":{"a":1100},"frontier":[` + point(`[{"from_ms":0,"bar":0.9},{"from_ms":0,"bar":0.2}]`) + `]}}`,
		// Presets of bars, as servers published them before the frontier.
		`{"end_of_turn":{` + times + `,"default":"a","presets":{"a":{"bars":[{"from_ms":0,"bar":0.9}]}}}}`,
		`{"end_of_turn":{` + times + `,"first_bar":0.7,"later_bar":0.2}}`,
	} {
		s.server.info = info
		_, err = s.client.Policy(context.Background())
		s.ErrorIs(err, ErrUnsupported, info)
	}
}

// The body carries no more than a prompt can show: the reply's last 800 characters, and the
// lines of the last six turns, a run of one side's lines being one turn.
func (s *ClientSuite) TestTheBodyCarriesWhatAPromptCanShow() {
	var lines []Line
	for i := range 9 {
		lines = append(lines, Line{Agent: i%2 == 1, Text: fmt.Sprintf("turn %d", i)})
	}
	lines = append(lines[:6], append([]Line{{Agent: true, Text: "turn 5, more"}}, lines[6:]...)...)
	lines[8].Text = "early " + strings.Repeat("late ", maxLineWords)
	_, err := s.client.Decide(context.Background(), Agent{}, Turn{Speaking: true, Said: "x" + strings.Repeat("é", maxSaid), Conversation: lines}, some)
	s.Require().NoError(err)
	got := s.server.turns[0]
	s.Equal(strings.Repeat("é", maxSaid), got.Said)
	want := slices.Clone(lines[3:])
	want[5].Text = strings.TrimSpace(strings.Repeat("late ", maxLineWords))
	s.Equal(want, got.Conversation)
	s.Equal("early "+strings.Repeat("late ", maxLineWords), lines[8].Text, "the caller's lines are theirs")
}

func (s *ClientSuite) TestNoAudioIsNotAsked() {
	_, err := s.client.Decide(context.Background(), booking, Turn{}, harness.Audio{})
	s.Require().Error(err)
	s.Zero(s.server.requests())
}

func (s *ClientSuite) TestDecideSendsSessionHeaderWithoutAddingItToTurnJSON() {
	_, err := s.client.Decide(s.T().Context(), booking, Turn{Speaker: caller, SessionID: "stream-abc-1"}, some)
	s.Require().NoError(err)
	_, err = s.client.Decide(s.T().Context(), booking, Turn{Speaker: caller}, some)
	s.Require().NoError(err)

	s.Require().Equal([]string{"stream-abc-1", ""}, s.server.sessions)
	s.Require().Equal([]bool{true, false}, s.server.hasSessionHeader, "empty SessionID must omit X-Session-Id completely")
	s.Require().Len(s.server.turnRaw, 2)
	for _, raw := range s.server.turnRaw {
		var fields map[string]any
		s.Require().NoError(json.Unmarshal(raw, &fields))
		s.NotContains(fields, "SessionID")
		s.NotContains(fields, "session_id")
	}
}

// The bar is the last of the bars to have begun by the check's time into the pause,
// raised on the turn's first pause.
func TestTheBarIsTheOneBegunByTheCheck(t *testing.T) {
	var info struct {
		EndOfTurn Policy `json:"end_of_turn"`
	}
	require.NoError(t, json.Unmarshal([]byte(testInfo), &info))
	p := info.EndOfTurn
	for _, c := range []struct {
		paused time.Duration
		want   float64
	}{{200 * time.Millisecond, 0.995}, {800 * time.Millisecond, 0.995}, {1099 * time.Millisecond, 0.995},
		{1100 * time.Millisecond, 0.20}, {2 * time.Second, 0.20}} {
		require.InDelta(t, c.want, p.Bar(p.DefaultEnding().Bars, c.paused, false), 1e-9, "%v into the pause", c.paused)
	}
	require.InDelta(t, 0.292, p.Bar(p.DefaultEnding().Bars, 1100*time.Millisecond, true), 1e-3)
	require.InDelta(t, 0.997, p.Bar(p.DefaultEnding().Bars, 800*time.Millisecond, true), 1e-3)
}

// HearerSuite reads the model's answers as the flow controller's rulings.
type HearerSuite struct {
	serverSuite
	hearer *Hearer
}

func TestHearerSuite(t *testing.T) {
	suite.Run(t, new(HearerSuite))
}

func (s *HearerSuite) SetupTest() {
	s.serverSuite.SetupTest()
	s.hearer = NewHearer(s.client, EndOfTurn{}, slog.New(slog.DiscardHandler))
}

func (s *HearerSuite) TestChecksForOneParticipantShareSessionHeaderAndAnotherGetsItsOwn() {
	s.answering(0.2, `{"disposition":"respond","floor":"continue"}`)
	// 1-2: same turn (Waited=true, Paused grows) must reuse one session ID.
	_, err := s.hearer.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-1", Audio: some, Paused: 200 * time.Millisecond})
	s.Require().NoError(err)
	_, err = s.hearer.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-1", Audio: some, Waited: true, Paused: 500 * time.Millisecond})
	s.Require().NoError(err)
	// 3: new turn for same participant (Waited=false) must rotate the session ID.
	_, err = s.hearer.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-1", Audio: some, Paused: 200 * time.Millisecond})
	s.Require().NoError(err)
	// 4: different participant (with non-ASCII ID) gets an isolated, PII-free ASCII session ID.
	_, err = s.hearer.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-2-nonascii-é", Audio: some, Paused: 200 * time.Millisecond})
	s.Require().NoError(err)
	// 5: full rolling Window (16 s) omits X-Session-Id so sliding windows do not thrash server LRU.
	fullWindow := harness.Audio{Type: pcmType, Data: some.Data, Duration: Window}
	_, err = s.hearer.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-1", Audio: fullWindow, Waited: true, Paused: 800 * time.Millisecond})
	s.Require().NoError(err)
	// 6: a separate Hearer instance uses an independent random prefix.
	other := NewHearer(s.client, EndOfTurn{}, slog.New(slog.DiscardHandler))
	_, err = other.Check(s.T().Context(), harness.FlowTurn{ParticipantID: "caller-1", Audio: some, Paused: 200 * time.Millisecond})
	s.Require().NoError(err)

	s.Require().Len(s.server.sessions, 6)
	s.Require().Equal([]bool{true, true, true, true, false, true}, s.server.hasSessionHeader)
	s.NotEmpty(s.server.sessions[0])
	s.Equal(s.server.sessions[0], s.server.sessions[1], "repeated ticks of one turn must share X-Session-Id")
	s.NotEqual(s.server.sessions[0], s.server.sessions[2], "a new turn for the same participant must rotate X-Session-Id")
	s.NotEqual(s.server.sessions[0], s.server.sessions[3], "another participant must get an isolated streaming session")
	s.NotEqual(s.server.sessions[2], s.server.sessions[3])
	s.Empty(s.server.sessions[4], "full-Window rolling audio must omit X-Session-Id")
	s.NotEqual(s.server.sessions[0], s.server.sessions[5], "separate Hearer instances must not collide")
	for i, id := range s.server.sessions {
		if !s.server.hasSessionHeader[i] {
			continue
		}
		s.NotContains(id, "caller-1", "session ID must not expose participant ID")
		s.NotContains(id, "caller-2", "session ID must not expose participant ID")
		s.LessOrEqual(len(id), 128)
		for j := range len(id) {
			s.GreaterOrEqual(id[j], byte(0x21), "X-Session-Id must be printable non-space ASCII")
			s.LessOrEqual(id[j], byte(0x7e), "X-Session-Id must be printable ASCII")
		}
	}
}

func (s *HearerSuite) answering(pEOT float64, ruling string) {
	s.server.decision = fmt.Sprintf(`{"answer":"wait","answer_probability":%v,"p_eot":%v,"options":[],"decide_ms":1,"ruling":%s}`, 1-pEOT, pEOT, ruling)
}

// p_eot of 0.6 doesn't end a turn at a check 800 ms into the pause, where the bar is 0.995,
// and ends it at one 1.1 s in, where the bar is 0.2, as a ruling the server read past wait.
func (s *HearerSuite) TestATurnHasEndedWhenPEndReachesTheBar() {
	s.answering(0.6, `{"disposition":"respond","floor":"continue","tool":"book"}`)
	first, err := s.hearer.Check(context.Background(), harness.FlowTurn{Audio: some, Waited: true, Paused: 800 * time.Millisecond})
	s.Require().NoError(err)
	s.False(first.Ended)
	s.InDelta(0.995, first.Bar, 1e-9)
	s.Equal("preset:safe", first.Ending.Name)
	s.Equal(harness.Decided{Disposition: harness.Wait, Floor: harness.Continue, Again: 300 * time.Millisecond}, first.Ruling)

	later, err := s.hearer.Check(context.Background(), harness.FlowTurn{Audio: some, Waited: true, Paused: 1100 * time.Millisecond})
	s.Require().NoError(err)
	s.True(later.Ended)
	s.Equal(harness.Decided{Disposition: harness.Respond, Floor: harness.Continue}, later.Ruling)
	s.Equal("book", later.Answer.Ruling.Tool, "the tool wanted is the answer's, for the log")
}

func (s *HearerSuite) TestATurnHasEndedAtTheCapWhateverTheModelSays() {
	s.answering(0.01, `{"disposition":"respond","floor":"continue"}`)
	got, err := s.hearer.Check(context.Background(), harness.FlowTurn{Audio: some, Waited: true, Paused: 2500 * time.Millisecond})
	s.Require().NoError(err)
	s.Equal(harness.Respond, got.Ruling.Disposition)
}

// Over the agent there is no wait to weigh, and the ruling is the model's.
func (s *HearerSuite) TestOverTheAgentTheRulingIsTheModels() {
	s.server.decision = `{"answer":"stop","answer_probability":0.8,"options":[],"decide_ms":1,"ruling":{"disposition":"wait","floor":"stop"}}`
	got, err := s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Speaking: true, Unfinished: true, Reply: "Your crossing is"})
	s.Require().NoError(err)
	s.Equal(harness.Decided{Disposition: harness.Wait, Floor: harness.Stop}, got)
	s.Equal(Turn{Speaker: caller, Speaking: true, Said: "Your crossing is", Unfinished: true}, s.server.turns[0])
}

// A participant's name never reaches the model, the agent's reply only matters over it, and
// the conversation is the caller's and the agent's words.
func (s *HearerSuite) TestATurnIsSaidInTheModelsTerms() {
	history := []llm.Message{{Role: llm.System, Content: "x"}, {Role: llm.User, Content: "hi"}, {Role: llm.Assistant, Content: "hello"}, {Role: llm.User, Content: " "}}
	_, err := s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Participant: "Alice", AnotherVoice: true, Reply: "hello", Unfinished: true, History: history})
	s.Require().NoError(err)
	s.Equal(Turn{Speaker: anotherVoice, Conversation: []Line{{Text: "hi"}, {Agent: true, Text: "hello"}}}, s.server.turns[0])
}

// Over the agent the model is told what it was trained on (the rows of floor's testdata):
// the conversation before the reply being spoken, which is not a line of it but what the agent
// "has so far said", and that as far as the caller has heard it. The conversation is what was
// said on the call: a turn typed or handed in by the app ("greet the user"), and a tool's
// result, are no caller's words.
func (s *HearerSuite) TestOverTheAgentTheModelIsToldWhatWasSaidAndHeard() {
	s.server.decision = `{"answer":"continue","answer_probability":0.8,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	reply := "Tomorrow in Lisbon it will be sunny and warm, with a high of twenty four degrees."
	history := []llm.Message{
		{Role: llm.User, Content: "greet the user in one short sentence", Typed: true},
		{Role: llm.Assistant, Content: "Hello, how can I help you today?"},
		{Role: llm.User, Content: "What's the weather like in Lisbon tomorrow?"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "get_weather"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"forecast":"sunny","high":24}`},
		{Role: llm.Assistant, Content: reply + " "},
	}
	_, err := s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Speaking: true, Unfinished: true, History: history,
		Reply: reply, Heard: "Tomorrow in Lisbon it will be", Measured: true})
	s.Require().NoError(err)
	s.Equal(Turn{Speaker: caller, Speaking: true, Unfinished: true, Said: "Tomorrow in Lisbon it will be", Conversation: []Line{
		{Agent: true, Text: "Hello, how can I help you today?"},
		{Text: "What's the weather like in Lisbon tomorrow?"},
	}}, s.server.turns[0])

	_, err = s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Speaking: true, Unfinished: true, History: history, Reply: reply})
	s.Require().NoError(err)
	s.Equal(reply, s.server.turns[1].Said, "what the caller heard unknown, the reply stands for it")
}

// The reply being said is no line of the conversation before it wherever the router keeps it:
// a reply that called a tool has the tool's result after it, which is no line either, and the
// reply was told twice, as a line of the agent's and as what it has so far said.
func (s *HearerSuite) TestTheReplyIsToldOnceWhenATurnFollowsItInTheHistory() {
	s.server.decision = `{"answer":"continue","answer_probability":0.8,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	reply := "Let me look that up for you."
	history := []llm.Message{
		{Role: llm.User, Content: "Where is my order?"},
		{Role: llm.Assistant, Content: reply, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup_order"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"status":"shipped"}`},
	}
	_, err := s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Speaking: true, Unfinished: true, History: history,
		Reply: reply, Heard: "Let me look", Measured: true})
	s.Require().NoError(err)
	s.Equal(Turn{Speaker: caller, Speaking: true, Unfinished: true, Said: "Let me look", Conversation: []Line{
		{Text: "Where is my order?"},
	}}, s.server.turns[0])
}

// A turn the agent starts after its own line, such as the answer after a tool's result, has
// said and written nothing yet: the line before it was said whole and is the conversation's,
// and the agent has so far said nothing of the turn. Taken for the reply being said, that line
// was dropped from the conversation and the model told the agent had never said it.
func (s *HearerSuite) TestATurnThatHasSaidNothingYetLeavesTheLineBeforeIt() {
	s.server.decision = `{"answer":"continue","answer_probability":0.8,"options":[],"decide_ms":1,"ruling":{"disposition":"ignore","floor":"continue"}}`
	line := "Let me look that up for you."
	history := []llm.Message{
		{Role: llm.User, Content: "Where is my order?"},
		{Role: llm.Assistant, Content: line, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup_order"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"status":"shipped"}`},
	}
	_, err := s.hearer.Hear(context.Background(), harness.FlowTurn{Audio: some, Speaking: true, Unfinished: true, History: history,
		Reply: line, Measured: true, Unsaid: true})
	s.Require().NoError(err)
	s.Equal(Turn{Speaker: caller, Speaking: true, Unfinished: true, Conversation: []Line{
		{Text: "Where is my order?"},
		{Agent: true, Text: line},
	}}, s.server.turns[0])
}

// transcribing is a floor (NewFloor) of a fake server, and the frames it is sent.
type transcribing struct {
	serverSuite
	transcriber *Transcriber
	languages   []string
	finalize    func() (bool, error)
	// phase and at keep the voice going from one frame to the next, and noise the line's
	// noise, floor loud.
	phase float64
	at    int
	noise uint32
	floor float64
}

func (s *transcribing) SetupTest() {
	s.serverSuite.SetupTest()
	s.client.format = Opus
	s.languages = []string{"en", "pt-BR"}
	s.floor = 16 // about -66 dBFS
	// The voice and the noise start over, so that a test hears the same line whatever ran
	// before it: over noise near voiceLevel, which frames the detector takes for speech
	// depends on where the voice's pitch is.
	s.phase, s.at, s.noise = 0, 0, 0
	s.open()
}

// open starts the floor, and sends the speech detector's warm-up, as a call's first moments.
func (s *transcribing) open() { s.openReading(time.Now) }

// reopen closes the floor and opens another, reading the clock now.
func (s *transcribing) reopen(now func() time.Time) {
	s.Require().NoError(s.transcriber.Close())
	s.openReading(now)
}

func (s *transcribing) openReading(now func() time.Time) {
	s.transcriber = NewFloor(s.client, s.languages, s.finalize, slog.New(slog.DiscardHandler))
	s.transcriber.now = now
	s.Require().NoError(s.transcriber.Start(context.Background()))
	transcriber := s.transcriber
	s.T().Cleanup(func() { s.Require().NoError(transcriber.Close()) })
	s.say(300, false)
}

// writes hands the floor what the other transcriber wrote of run, and says whether it took it.
func (s *transcribing) writes(run int64, mode stt.Mode, text string) bool {
	return s.transcriber.Heard(stt.Transcript{Participant: stt.Participant{ID: "p"}, Mode: mode, Utterance: run, Text: text,
		Provider: "stub", Model: "stub-1"})
}

// requests are the server's transcription requests, by how much audio each carried.
func (s *transcribing) requests() []int {
	s.server.mu.Lock()
	defer s.server.mu.Unlock()
	var out []int
	for _, body := range s.server.audio {
		out = append(out, decoded(s.T(), body))
	}
	return out
}

// say sends ms of 20 ms frames of the line's noise, voiced or quiet.
func (s *transcribing) say(ms int, voiced bool) {
	for range ms / 20 {
		frame := make([]int16, frameSamples)
		for i := range frame {
			s.noise = s.noise*1664525 + 1013904223
			frame[i] = int16((float64(s.noise>>16)/65535*2 - 1) * s.floor)
		}
		if voiced {
			// The transcription service's voiced fixture: a wandering pitch, its harmonics
			// and a syllable's rhythm, which the speech detector scores as speech.
			for i := range frame {
				second := float64(s.at) / SampleRate
				pitch := 150 + 30*math.Sin(2*math.Pi*0.5*second) + 12*math.Sin(2*math.Pi*1.3*second)
				s.phase += 2 * math.Pi * pitch / SampleRate
				value := 0.6*math.Sin(s.phase) + 0.25*math.Sin(2*s.phase) + 0.15*math.Sin(3*s.phase)
				envelope := 0.5 + 0.5*math.Pow(0.5+0.5*math.Sin(2*math.Pi*4.2*second), 1.5)
				frame[i] += int16(24000 * value * envelope)
				s.at++
			}
		}
		s.send(frame)
	}
}

func (s *transcribing) send(frame []int16) {
	s.Require().NoError(s.transcriber.ProcessAudio(audio.PcmData{Samples: frame, SampleRate: SampleRate, Channels: 1}, stt.Participant{ID: "p"}))
}

// answered waits for the check asked to have answered.
func (s *transcribing) answered() {
	s.Eventually(func() bool {
		s.transcriber.mu.Lock()
		defer s.transcriber.mu.Unlock()
		return s.transcriber.pause.state != pauseChecking
	}, 5*time.Second, time.Millisecond)
}

// idle waits for the goroutines the transcriber has set going to be done: a pause's words, kept
// off the check's own goroutine (await), are written by then, however long it takes to be run, so
// the next frame is the one after them, as it is on a call where they are written within a frame
// or so. The frames come from the test, so none starts a goroutine while it waits.
func (s *transcribing) idle() {
	s.T().Helper()
	done := make(chan struct{})
	go func() {
		s.transcriber.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.FailNow("the transcriber's goroutines did not finish")
	}
}

// next is the next event of type E.
func next[E stt.Event](s *transcribing) E {
	s.T().Helper()
	for {
		select {
		case event := <-s.transcriber.Events():
			if typed, ok := event.(E); ok {
				return typed
			}
		case <-time.After(5 * time.Second):
			s.FailNow("no event")
		}
	}
}

// none says no transcript comes.
func (s *transcribing) none() {
	s.T().Helper()
	for {
		select {
		case event := <-s.transcriber.Events():
			_, ok := event.(stt.Transcript)
			s.Require().False(ok, "a transcript: %+v", event)
		case <-time.After(100 * time.Millisecond):
			return
		}
	}
}

// skewed is a clock running skew ahead of the wall.
func skewed(skew *atomic.Int64) func() time.Time {
	return func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
}

// fakeClock is a manual cutClock whose timers fire only when Advance moves past their
// deadline, so tests sending seconds of audio frames do not race against wall-clock finalWait.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clock  *fakeClock
	until  time.Time
	fn     func()
	active bool
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) cutTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, until: c.now.Add(d), fn: f, active: true}
	c.timers = append(c.timers, t)
	return t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	kept := c.timers[:0]
	for _, t := range c.timers {
		if !t.active {
			continue
		}
		if !c.now.Before(t.until) {
			t.active = false
			due = append(due, t)
		} else {
			kept = append(kept, t)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, t := range due {
		t.fn()
	}
}

func (c *fakeClock) activeTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, t := range c.timers {
		if t.active {
			n++
		}
	}
	return n
}

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := t.active
	t.active = false
	return was
}

func (t *fakeTimer) Reset(d time.Duration) bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := t.active
	t.until = t.clock.now.Add(d)
	t.active = true
	if !slices.Contains(t.clock.timers, t) {
		t.clock.timers = append(t.clock.timers, t)
	}
	return was
}

// speech is a voice-like test signal: a falling pitch with its harmonics, swelling and
// fading as syllables do.
func speech(n int) []int16 {
	out := make([]int16, n)
	phase := 0.0
	for i := range out {
		t := float64(i) / SampleRate
		pitch := 140 + 40*math.Sin(2*math.Pi*0.7*t)
		phase += 2 * math.Pi * pitch / SampleRate
		var v float64
		for h := 1.0; h <= 12; h++ {
			v += math.Sin(h*phase) / h
		}
		out[i] = int16(5000 * v * (0.6 + 0.4*math.Sin(2*math.Pi*3*t)))
	}
	return out
}

// demux reads an Ogg Opus body back: its packets and granule positions, and its pre-skip.
func demux(t *testing.T, body []byte) ([][]byte, []uint64, int) {
	t.Helper()
	r, err := ogg.NewReader(bytes.NewReader(body))
	require.NoError(t, err)
	require.EqualValues(t, 1, r.Channels())
	var packets [][]byte
	var granules []uint64
	for {
		packet, granule, err := r.ReadPacket()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		packets, granules = append(packets, slices.Clone(packet)), append(granules, granule)
	}
	return packets, granules, int(r.PreSkip())
}

// decode is what a decoder that starts on body's first packet hears: the audio at 16 kHz,
// less the pre-skip, to the last page's granule position.
func decode(t *testing.T, body []byte) []int16 {
	t.Helper()
	packets, granules, preSkip := demux(t, body)
	decoder, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(SampleRate, 1))
	require.NoError(t, err)
	var pcm []int16
	buf := make([]int16, 5760)
	for _, packet := range packets {
		n, err := decoder.DecodeInt16(packet, buf)
		require.NoError(t, err)
		pcm = append(pcm, buf[:n]...)
	}
	return pcm[preSkip/3 : granules[len(granules)-1]/3]
}

func decoded(t *testing.T, body []byte) int { return len(decode(t, body)) }

// What the stream writes is the packets it encoded, as each arrived, in pieces of whatever
// size, and they decode back to the audio written: the frames of its last 16 s, from the
// first frame's start.
func TestAStreamDecodesBackToWhatItWasWritten(t *testing.T) {
	stream, err := newStream(Opus, Window)
	require.NoError(t, err)
	written := speech(30 * SampleRate)
	for at, sizes := 0, []int{160, 333, 960, 320, 7}; at < len(written); {
		n := min(sizes[at%len(sizes)], len(written)-at)
		require.NoError(t, stream.Write(written[at:at+n]))
		at += n
	}
	frames := len(written) / frameSamples
	require.EqualValues(t, frames, stream.Frames())

	got := stream.Last(Window)
	require.Equal(t, "audio/ogg", got.Type)
	require.Equal(t, Window, got.Duration)
	packets, granules, preSkip := demux(t, got.Data)
	held := int(Window / frame)
	require.Len(t, packets, held)
	require.LessOrEqual(t, bytes.Count(got.Data, []byte("OggS")), 2+held/255+1, "packets laced many to a page")
	for i, packet := range packets {
		require.Equal(t, stream.frames[(stream.next+i)%held], packet, "packet %d", i)
	}
	require.EqualValues(t, 312, preSkip, "the encoder's lookahead, 6.5 ms, at 48 kHz")
	require.EqualValues(t, held*960, granules[len(granules)-1])

	heard := decode(t, got.Data)
	require.Len(t, heard, held*frameSamples-104)
	// The audio heard is the audio written, in time: an encoder codes a sound, not its
	// waveform, so the two are compared by their loudness frame by frame, and by where
	// they line up best. A decoder that starts mid-stream converges within a few frames.
	written = written[(frames-held)*frameSamples:]
	require.Greater(t, correlation(loudness(written[960:len(heard)]), loudness(heard[960:])), 0.95)
	lag, best := 0, math.Inf(-1)
	for shift := -frameSamples; shift <= frameSamples; shift++ {
		if c := correlation(toFloat(written[2*frameSamples+shift:][:SampleRate]), toFloat(heard[2*frameSamples:][:SampleRate])); c > best {
			lag, best = shift, c
		}
	}
	require.InDelta(t, 0, lag, 4, "the pre-skip lines the audio up with what was written")
}

// A packet of 255 bytes or more takes several lacing values, and a page holds at most 255.
func TestOggLacesEveryPacketWhole(t *testing.T) {
	var packets [][]byte
	for i, size := range append([]int{1, 254, 255, 256, 510, 600}, slices.Repeat([]int{3}, 300)...) {
		packets = append(packets, bytes.Repeat([]byte{byte(i)}, size))
	}
	got, granules, _ := demux(t, oggOpus(packets, 312))
	require.Equal(t, packets, got)
	require.EqualValues(t, len(packets)*960, granules[len(granules)-1])
}

// loudness is each frame's root mean square.
func loudness(pcm []int16) []float64 {
	var out []float64
	for f := range slices.Chunk(pcm, frameSamples) {
		var sum float64
		for _, v := range f {
			sum += float64(v) * float64(v)
		}
		out = append(out, math.Sqrt(sum/float64(len(f))))
	}
	return out
}

func toFloat(pcm []int16) []float64 {
	out := make([]float64, len(pcm))
	for i, v := range pcm {
		out[i] = float64(v)
	}
	return out
}

// correlation is Pearson's of two series of the same length.
func correlation(a, b []float64) float64 {
	n := float64(min(len(a), len(b)))
	var sa, sb, saa, sbb, sab float64
	for i := range int(n) {
		sa, sb = sa+a[i], sb+b[i]
		saa, sbb, sab = saa+a[i]*a[i], sbb+b[i]*b[i], sab+a[i]*b[i]
	}
	return (sab - sa*sb/n) / math.Sqrt((saa-sa*sa/n)*(sbb-sb*sb/n))
}

// Less than the window is what was heard, and nothing is nothing.
func TestAStreamSendsWhatItHas(t *testing.T) {
	stream, err := newStream(Opus, Window)
	require.NoError(t, err)
	require.Empty(t, stream.Last(Window).Data)
	require.NoError(t, stream.Write(speech(frameSamples*5/2)))
	got := stream.Last(Window)
	require.Equal(t, 2*frame, got.Duration, "half a frame waits for the rest")
	require.Equal(t, 2*frameSamples-104, decoded(t, got.Data))
	require.Equal(t, frame, stream.Last(frame).Duration)
}

// PCM is the frames' samples as they were written.
func TestAPCMStreamIsTheSamples(t *testing.T) {
	stream, err := newStream(PCM, time.Second)
	require.NoError(t, err)
	written := speech(3 * SampleRate)
	require.NoError(t, stream.Write(written))
	got := stream.Last(time.Second)
	require.Equal(t, pcmType, got.Type)
	require.Equal(t, audio.PcmData{Samples: written[2*SampleRate:], SampleRate: SampleRate, Channels: 1}.Bytes(), got.Data)
}

// Writing a frame allocates nothing once its slot in the ring has room for the packet.
func TestAStreamWritesWithoutAllocating(t *testing.T) {
	stream, err := newStream(Opus, time.Second)
	require.NoError(t, err)
	quiet := make([]int16, frameSamples)
	for range 2 * 50 {
		require.NoError(t, stream.Write(quiet))
	}
	require.Zero(t, testing.AllocsPerRun(100, func() { _ = stream.Write(quiet) }))
}

// Growing slices of an Opus stream decode to bit-identical leading PCM across completed 1 s chunks,
// across the 255-frame (5.1 s) Ogg page boundary, and for later utterances starting mid-stream,
// which is what lets the server's strict-causal encoder cache reuse prior chunks on every tick.
func TestAnOpusStreamPreservesBitExactLeadingPCMAsAudioGrows(t *testing.T) {
	stream, err := newStream(Opus, Window)
	require.NoError(t, err)
	written := speech(10 * SampleRate)

	var prev []int16
	at := 0
	for _, ms := range []int{1200, 1500, 2100, 2700, 3300, 5200, 6000} {
		end := ms * SampleRate / 1000
		require.NoError(t, stream.Write(written[at:end]))
		at = end
		got := decode(t, stream.Last(time.Duration(ms)*time.Millisecond).Data)
		if prev != nil {
			require.Greater(t, len(got), len(prev))
			require.Equal(t, prev, got[:len(prev)], "leading decoded PCM must stay bit-exact at %d ms", ms)
		}
		prev = got
	}

	// Second utterance starting mid-stream (after 6 s already written): Last(utLen) starts at a
	// non-zero ring frame offset and must still preserve bit-exact leading PCM as it grows.
	prev = nil
	utStart := at
	for _, utMs := range []int{1200, 1800, 2600, 3400} {
		end := utStart + utMs*SampleRate/1000
		require.NoError(t, stream.Write(written[at:end]))
		at = end
		got := decode(t, stream.Last(time.Duration(utMs)*time.Millisecond).Data)
		if prev != nil {
			require.Greater(t, len(got), len(prev))
			require.Equal(t, prev, got[:len(prev)], "mid-stream utterance leading PCM must stay bit-exact at %d ms", utMs)
		}
		prev = got
	}
}

// benchSpeech is CHORUS_ASR_WAV's audio, a 16 kHz mono 16-bit WAV, or the test signal.
func benchSpeech(b *testing.B, n int) []int16 {
	path := os.Getenv("CHORUS_ASR_WAV")
	if path == "" {
		return speech(n)
	}
	raw, err := os.ReadFile(path)
	require.NoError(b, err)
	at := bytes.Index(raw, []byte("data"))
	pcm := audio.FromBytes(raw[at+8:at+8+int(binary.LittleEndian.Uint32(raw[at+4:]))], SampleRate, 1).Samples
	for len(pcm) < n {
		pcm = append(pcm, pcm...)
	}
	return pcm[:n]
}

// What a participant's audio costs as it arrives: one frame encoded.
func BenchmarkAFrame(b *testing.B) {
	for _, format := range []Format{Opus, PCM} {
		b.Run(string(format), func(b *testing.B) {
			pcm := benchSpeech(b, 60*SampleRate)
			stream, err := newStream(format, Window)
			require.NoError(b, err)
			b.ResetTimer()
			for i := range b.N {
				at := i % (len(pcm) / frameSamples) * frameSamples
				_ = stream.Write(pcm[at : at+frameSamples])
			}
		})
	}
}

// What a decision costs the router: the body of a full window.
func BenchmarkADecisionsBody(b *testing.B) {
	for _, format := range []Format{Opus, PCM} {
		b.Run(string(format), func(b *testing.B) {
			stream, err := newStream(format, Window)
			require.NoError(b, err)
			require.NoError(b, stream.Write(benchSpeech(b, int(Window/time.Second)*SampleRate)))
			turn := Turn{Speaker: caller, Conversation: []Line{{Agent: true, Text: "Weather line, how can I help?"}}}
			var size int
			b.ResetTimer()
			for range b.N {
				body, _, err := decisionBody(turn, stream.Last(Window), nil)
				require.NoError(b, err)
				size = len(body)
			}
			b.ReportMetric(float64(size), "bytes")
		})
	}
}
