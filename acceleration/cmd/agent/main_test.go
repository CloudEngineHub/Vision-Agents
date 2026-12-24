package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"

	getstream "github.com/GetStream/getstream-go/v5"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/audiofloor"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation/chattest"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sttrouter"
)

// The chorus-asr server is floor control only and is not registered as an STT transcriber.
func TestTheAudioFloorIsNotAnSTTTranscriber(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotImplemented)
	}))
	t.Cleanup(srv.Close)
	for _, name := range []string{postgresEnvVar, redisEnvVar, configEnvVar} {
		t.Setenv(name, "")
	}
	t.Setenv("ROUTER_CHORUS_ASR_URL", srv.URL)

	floor, err := openAudioFloor(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NotNil(t, floor)
	mode, err := floorControlOf("", floor)
	require.NoError(t, err)
	require.Equal(t, audiofloor.Off, mode)

	routers, cleanup, err := buildRouters(context.Background(), 0, 0, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(cleanup)
	_, err = routers.stt.Start(context.Background(), sttrouter.Request{Target: "stream/chorus-asr", CustomerID: "acme"})
	require.Error(t, err, "stream/chorus-asr must not be startable as an STT target")
	require.Zero(t, asked.Load(), "no agent, policy or decision")
}

// The agent's floor control is its own: stream/chorus-asr needs a server, and the router's
// old setting is warned of and acted on for nothing.
func TestTheAgentsFloorControlIsItsOwn(t *testing.T) {
	t.Setenv("ROUTER_CHORUS_ASR_URL", "")
	t.Setenv("ROUTER_CHORUS_ASR_MODE", "act")
	var said bytes.Buffer
	floor, err := openAudioFloor(slog.New(slog.NewTextHandler(&said, nil)))
	require.NoError(t, err)
	require.Nil(t, floor)
	require.Contains(t, said.String(), "ROUTER_CHORUS_ASR_MODE")
	require.Contains(t, said.String(), "floor_control")

	_, err = floorControlOf("stream/chorus-asr", nil)
	require.ErrorContains(t, err, "ROUTER_CHORUS_ASR_URL")
	chosen, err := floorControlOf("stream/chorus-asr", audiofloor.New("http://floor:8080", audiofloor.Opus, nil))
	require.NoError(t, err)
	require.Equal(t, audiofloor.Act, chosen)
	for _, named := range []string{"act", "chorus-asr"} {
		_, err = floorControlOf(named, nil)
		require.ErrorContains(t, err, "stream/chorus-asr, or empty")
	}
}

// A provider that echoes the request's headers in its error puts the key the agent sent into the
// failure; the agent's log keeps the provider's reason and not the key, and still logs at its level.
func TestTheAgentsLogKeepsAProvidersReasonAndNotTheKeyItEchoed(t *testing.T) {
	key := rand.Text()
	var out bytes.Buffer
	logger := newLogger(&out, slog.LevelWarn)
	logger.Info("below the level")
	logger.Error("agent failure", "error", errors.New("502 Bad Gateway: upstream error: failed to connect to local service\n"+
		"request headers: Authorization: Bearer sk-test-"+key))

	require.NotContains(t, out.String(), key)
	require.NotContains(t, out.String(), "below the level")
	require.Contains(t, out.String(), `msg="agent failure" error="502 Bad Gateway: upstream error: failed to connect to local service\nrequest headers: [redacted]"`)
}

// The logger main builds takes a key out of a failure: a -floor-control that names one is
// refused, and the refusal is logged without it.
func TestTheAgentBinaryLogsAFailureWithoutTheKeyInIt(t *testing.T) {
	if value := os.Getenv("AGENT_MAIN_TEST_FLOOR_CONTROL"); value != "" {
		os.Args = []string{"agent", "-call", "c1", "-demo=false", "-floor-control", value}
		main()
		return
	}
	key := rand.Text()
	command := exec.Command(os.Args[0], "-test.run=^TestTheAgentBinaryLogsAFailureWithoutTheKeyInIt$")
	command.Env = append(os.Environ(), "AGENT_MAIN_TEST_FLOOR_CONTROL=Bearer sk-test-"+key)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	require.Error(t, command.Run(), "the agent took a -floor-control it does not know")

	require.NotContains(t, stderr.String(), key)
	require.Contains(t, stderr.String(), `msg="agent stopped" error="-floor-control is stream/chorus-asr, or empty for the default flow controller, got \"[redacted]\""`)
}

// A provider that echoes the request's headers puts the key into the failure the agent
// reports; what it prints keeps the reason and not the key.
func TestTheAgentPrintsAFailureWithoutTheKeyItEchoed(t *testing.T) {
	key := rand.Text()
	failure := errors.New("502 Bad Gateway: upstream error\nrequest headers: Authorization: Bearer sk-test-" + key)
	events := make(chan agent.Event, 2)
	events <- agent.Error{Context: "llm", Err: failure}
	events <- agent.ToolRan{Tool: "lookup", Err: failure}
	close(events)
	var stderr bytes.Buffer
	report(events, nil, &stderr)

	require.Equal(t, "llm failed: 502 Bad Gateway: upstream error\nrequest headers: [redacted]\n"+
		"  lookup failed: 502 Bad Gateway: upstream error\nrequest headers: [redacted]\n", stderr.String())
}

// testAgentID is the agent whose channel the transcript tests open.
const testAgentID = "front-desk"

// agentChannelOf makes the agent's channel in a fresh Chat, saved for customer, or for none
// when customer is "", and returns the options the agent opens its transcript with.
func agentChannelOf(t *testing.T, customer string) (*chattest.Server, chatlog.Options) {
	t.Helper()
	chat := chattest.NewServer(t)
	creator := "vision-agent"
	data := &getstream.ChannelInput{CreatedByID: &creator}
	if customer != "" {
		data.Custom = map[string]any{conversation.CustomerField: customer}
	}
	_, err := chat.Client.Chat().GetOrCreateChannel(context.Background(), "agent", testAgentID, &getstream.GetOrCreateChannelRequest{Data: data})
	require.NoError(t, err)
	return chat, chatlog.Options{
		AgentID: testAgentID, Agent: chatlog.User{ID: "vision-agent"}, Client: chat.Client, Logger: slog.New(slog.DiscardHandler),
	}
}

// An agent channel the router saved for a customer is no reason to stop the agent: it warns
// and runs without a transcript.
func TestTheAgentRunsWithoutATranscriptWhenItsChannelIsSavedForACustomer(t *testing.T) {
	chat, options := agentChannelOf(t, "customer-2")
	var said bytes.Buffer

	published, closeTranscript, err := openTranscript(context.Background(), options, newLogger(&said, slog.LevelWarn))

	require.NoError(t, err)
	require.Nil(t, published)
	closeTranscript()
	require.Contains(t, said.String(), `msg="not storing the transcript"`)
	require.Contains(t, said.String(), "conversation: the channel belongs to another customer")
	require.Empty(t, chat.Messages(testAgentID))
}

// Any other failure to open the transcript keeps stopping the agent.
func TestTheAgentStopsWhenItsTranscriptCannotBeOpenedForAnotherReason(t *testing.T) {
	chat, options := agentChannelOf(t, "")
	chat.Fail(http.MethodPost, "/query")

	published, _, err := openTranscript(context.Background(), options, slog.New(slog.DiscardHandler))

	require.Error(t, err)
	require.NotErrorIs(t, err, conversation.ErrChannelOfAnother)
	require.Nil(t, published)
}

// A channel nobody saved for a customer is written as before.
func TestTheAgentWritesIntoAChannelNoCustomerIsSavedOn(t *testing.T) {
	chat, options := agentChannelOf(t, "")

	published, closeTranscript, err := openTranscript(context.Background(), options, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NotNil(t, published)
	transcript, ok := published.(*chatlog.Log)
	require.True(t, ok)
	transcript.Reply("said by the agent")
	closeTranscript()

	require.Equal(t, []string{"said by the agent"}, chat.Messages(testAgentID))
}

// An agent that cannot build its transcript still runs, as before.
func TestTheAgentRunsWithoutATranscriptItCannotBuild(t *testing.T) {
	var said bytes.Buffer

	published, closeTranscript, err := openTranscript(context.Background(), chatlog.Options{AgentID: testAgentID}, newLogger(&said, slog.LevelWarn))

	require.NoError(t, err)
	require.Nil(t, published)
	closeTranscript()
	require.Contains(t, said.String(), `msg="not storing the transcript"`)
}
