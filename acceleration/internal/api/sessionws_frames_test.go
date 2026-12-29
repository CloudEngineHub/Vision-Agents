package api

import (
	"context"
	"crypto/rand"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/agent"
	"github.com/GetStream/Vision-Agents/acceleration/internal/chatlog"
	"github.com/GetStream/Vision-Agents/acceleration/internal/conversation"
	"github.com/GetStream/Vision-Agents/acceleration/internal/dispatch"
	"github.com/GetStream/Vision-Agents/acceleration/internal/errcode"
	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/policy"
	"github.com/GetStream/Vision-Agents/acceleration/internal/providerfailure"
	"github.com/GetStream/Vision-Agents/acceleration/internal/quota"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/sandbox"
	"github.com/GetStream/Vision-Agents/acceleration/internal/session"
	"github.com/GetStream/Vision-Agents/acceleration/internal/store"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

func TestAnAgentOnACallJoinsOnTheCall(t *testing.T) {
	sent, ok := toSessionFrame(agent.Joined{At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})

	require.True(t, ok)
	require.Equal(t, true, sent["on_call"], "a client would take the call for over")
}

func TestAnAgentHoldingTheConversationInWritingJoinsOnNoCall(t *testing.T) {
	// Voice stopping sends this and no left, so a client reading it as on the call holds every
	// written reply waiting for a voice.
	sent, ok := toSessionFrame(agent.Joined{At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Text: true})

	require.True(t, ok)
	require.Equal(t, false, sent["on_call"])
}

func TestABlockedFrameNamesTheGuardrailsKindAndNotItsModel(t *testing.T) {
	sent, ok := toSessionFrame(agent.Blocked{TurnID: "turn-1", Reason: "off topic", Probability: 0.98, Kind: "decision_model"})

	require.True(t, ok)
	require.Equal(t, "blocked", sent["type"])
	require.Equal(t, "turn-1", sent["turn_id"])
	require.Equal(t, "decision_model", sent["kind"])
	// The model that answered is internal to Stream, and this socket reaches end users.
	require.NotContains(t, sent, "model")
}

func TestASettledTaskListsTheFilesItsCodeHandedBack(t *testing.T) {
	render := sandbox.Attachment{Name: "teapot.png", MIME: "image/png", URL: "https://cdn.example/teapot.png", Size: 3}

	sent, ok := toSessionFrame(agent.TaskSettled{TaskID: "task-1", Skill: "render", Text: "A teapot.", Files: []sandbox.Attachment{render}})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `[{"name":"teapot.png","mime_type":"image/png","url":"https://cdn.example/teapot.png","size":3}]`,
		string(mustField(t, raw, "files")))
}

func TestASettledTaskWithNoFilesSaysSoWithAnEmptyList(t *testing.T) {
	sent, ok := toSessionFrame(agent.TaskSettled{TaskID: "task-1", Text: "Twelve."})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(mustField(t, raw, "files")))
}

func TestAToolStartedWithoutPreSpeechIsTheFrameItAlwaysWas(t *testing.T) {
	// The bytes base sends, for a tool whose binding names no phrase or that is no
	// connector's at all.
	at := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	sent, ok := toSessionFrame(agent.ToolStarted{ID: "call-1", TurnID: "turn-1", Tool: "crm__slow", StartedAt: at})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `{"started_at":"2026-10-07T12:00:00Z","tool":"crm__slow","tool_call_id":"call-1","turn_id":"turn-1","type":"tool_started"}`,
		string(raw))
}

func TestAFinishedToolCallCarriesItsWholeState(t *testing.T) {
	at := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	sent, ok := toSessionFrame(session.ToolCallChanged{Phase: session.ToolCallFinished, State: session.ToolCallState{
		ID: "call-1", Tool: "book_flight", TurnID: "turn-1", Status: session.ToolCallSuccess,
		Progress: "Booking", StartedAt: at, Duration: 1500 * time.Millisecond, ApprovedAt: at.Add(time.Second),
	}})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"tool_call.finished","tool_call_id":"call-1","tool":"book_flight","turn_id":"turn-1",
		"status":"success","progress":"Booking","started_at":"2026-10-07T12:00:00Z","duration_ms":1500,
		"approved_at":"2026-10-07T12:00:01Z"}`, string(raw))
}

func TestAToolCallsDataIsInItsStateAndAnUpdateWithOnlyDataSaysNothing(t *testing.T) {
	sent, ok := toSessionFrame(session.ToolCallChanged{Phase: session.ToolCallProgress, State: session.ToolCallState{
		ID: "call-1", Tool: "search_flights", Status: session.ToolCallInProgress, Custom: map[string]any{"cheapest": 129},
	}})
	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `{"cheapest":129}`, string(mustField(t, raw, "custom")))

	_, said := toSessionFrame(agent.ToolUpdated{ID: "call-1", Tool: "search_flights", Custom: map[string]any{"cheapest": 129}})
	require.False(t, said, "an update with only data was sent as something said")
}

func TestAToolStartedCarriesItsBindingsPreSpeech(t *testing.T) {
	at := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	sent, ok := toSessionFrame(agent.ToolStarted{ID: "call-1", TurnID: "turn-1", Tool: "crm__slow", StartedAt: at,
		PreSpeech: "Let me pull that up."})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `"Let me pull that up."`, string(mustField(t, raw, "pre_speech")))
}

func mustField(t *testing.T, raw []byte, name string) json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	require.Contains(t, fields, name)
	return fields[name]
}

func TestATurnFrameCarriesWhenTheFirstFrameWasQueuedAndHeard(t *testing.T) {
	sent, ok := toSessionFrame(agent.Turn{
		TurnID:               "turn-1",
		RoundtripMs:          1400,
		SpeechEndToAudioMs:   1520,
		FirstFrameQueuedMs:   880,
		FirstAudibleFrameMs:  940,
		SpeechEndToAudibleMs: 1060,
	})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `1400`, string(mustField(t, raw, "roundtrip_ms")), "the figure taken at the return is kept")
	require.JSONEq(t, `880`, string(mustField(t, raw, "first_frame_queued_ms")))
	require.JSONEq(t, `940`, string(mustField(t, raw, "first_audible_frame_ms")))
	require.JSONEq(t, `1060`, string(mustField(t, raw, "speech_end_to_audible_ms")))
}

func TestATimelineEntryCarriesWhenTheFirstFrameWasQueuedAndHeard(t *testing.T) {
	queued, audible, speechEnd, roundtrip := 880.0, 940.0, 1060.0, 1400.0
	turns := []store.Turn{
		{TurnID: "turn-1", RoundtripMs: &roundtrip, FirstFrameQueuedMs: &queued,
			FirstAudibleFrameMs: &audible, SpeechEndToAudibleMs: &speechEnd},
		{TurnID: "turn-2", RoundtripMs: &roundtrip},
	}

	timeline := buildCallTimeline(turns, nil, nil, nil)

	require.Len(t, timeline, 2)
	require.Equal(t, &queued, timeline[0].FirstFrameQueuedMs)
	require.Equal(t, &audible, timeline[0].FirstAudibleFrameMs)
	require.Equal(t, &speechEnd, timeline[0].SpeechEndToAudibleMs)
	require.Equal(t, &roundtrip, timeline[0].RoundtripMs, "the figure taken at the return is kept")
	require.Nil(t, timeline[1].FirstFrameQueuedMs, "an edge that does not report them leaves them out")
	require.Nil(t, timeline[1].FirstAudibleFrameMs)
}

func TestATimelineEntryDoesNotTakeAReplyTalkedOverAsSaid(t *testing.T) {
	start := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	turns := []store.Turn{{TurnID: "turn-1", StartedAt: start}}
	said := []chatlog.Spoken{
		{Speaker: "alice", Text: "Is it raining?", At: start.Add(-time.Second)},
		{Speaker: "agent", Agent: true, Text: "It is, and it will be all week.", At: start.Add(time.Second), Interrupted: true},
	}

	timeline := buildCallTimeline(turns, said, nil, nil)

	require.Equal(t, "Is it raining?", *timeline[0].Heard)
	require.Nil(t, timeline[0].Said, "what it was going to say is not what it said")
}

func TestTheWordsOfALineNameItFromTheFirstOfThemToItsRuling(t *testing.T) {
	// The stored transcript keeps a participant's line under this id, so a watcher can tell
	// the words it is shown live and the line read back later apart from a second line.
	for _, event := range []agent.Event{
		agent.SpeechStarted{LineID: "line-1", At: time.Unix(100, 0).UTC()},
		agent.SpeechStopped{LineID: "line-1", At: time.Unix(102, 0).UTC()},
		agent.Hearing{Text: "where is", LineID: "line-1"},
		agent.Heard{Text: "Where is my order?", LineID: "line-1"},
		agent.Decided{Kind: string(agent.ActIgnore), LineID: "line-1"},
	} {
		sent, ok := toSessionFrame(event)
		require.True(t, ok)
		require.Equal(t, "line-1", sent["line_id"])
	}
}

func TestAFrameAboutNoLineLeavesTheLineOut(t *testing.T) {
	sent, ok := toSessionFrame(agent.Heard{Text: "typed into the call"})

	require.True(t, ok)
	require.NotContains(t, sent, "line_id")
	require.NotContains(t, sent, "revision")
	require.NotContains(t, sent, "provider_finality")
	require.NotContains(t, sent, "capture_status")
}

func TestAScriptedLineIsShownAsSaid(t *testing.T) {
	sent, ok := toSessionFrame(agent.Said{TurnID: "say-1", Text: "Hi, thanks for getting in touch."})

	require.True(t, ok)
	require.Equal(t, "said", sent["type"], "a client waiting on the model's answer would take it for one")
	require.Equal(t, "say-1", sent["turn_id"])
	require.Equal(t, "Hi, thanks for getting in touch.", sent["text"])
}

func TestALineSaidUnaskedSaysWhatItIsFor(t *testing.T) {
	greeting, ok := toSessionFrame(agent.Said{TurnID: "say-1", Text: "Hi.", Purpose: agent.PurposeGreeting})
	require.True(t, ok)
	require.Equal(t, agent.PurposeGreeting, greeting["purpose"])

	checkIn, ok := toSessionFrame(agent.Responded{TurnID: "back-1", Text: "Still there?", Purpose: agent.PurposeCheckIn})
	require.True(t, ok)
	require.Equal(t, agent.PurposeCheckIn, checkIn["purpose"])

	answer, ok := toSessionFrame(agent.Responded{TurnID: "turn-1", Text: "Yes."})
	require.True(t, ok)
	require.NotContains(t, answer, "purpose")
}

func TestAReplyTheModelDidNotFinishSaysWhy(t *testing.T) {
	cut, ok := toSessionFrame(agent.Responded{TurnID: "turn-1", Text: "First, unplug the", IncompleteReason: llm.ReasonMaxOutputTokens})
	require.True(t, ok)
	require.Equal(t, "max_output_tokens", cut["incomplete_reason"])

	whole, ok := toSessionFrame(agent.Responded{TurnID: "turn-2", Text: "Yes."})
	require.True(t, ok)
	require.NotContains(t, whole, "incomplete_reason")
}

// flowCall is a flow decision's model call as the router reports it.
func flowCall(success bool, errorCode string) llm.CallTiming {
	return llm.CallTiming{OperationID: "op-1", Purpose: "flow", TurnID: "turn-1", Provider: "stub", Model: "fast",
		TTFTMs: 80, DurationMs: 110, Success: success, ErrorCode: errorCode, InputTokens: 10, OutputTokens: 2}
}

func TestAServedModelCallIsTheFrameItAlwaysWas(t *testing.T) {
	// The bytes base 7b510a431 sends for this call.
	sent, ok := toSessionFrame(agent.ModelCall{CallTiming: flowCall(true, "")})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `{"duration_ms":110,"model":"fast","operation_id":"op-1","provider":"stub","purpose":"flow","success":true,"ttft_ms":80,"turn_id":"turn-1","type":"model_call"}`,
		string(raw))
}

func TestACancelledModelCallSaysItWasCancelled(t *testing.T) {
	sent, ok := toSessionFrame(agent.ModelCall{CallTiming: flowCall(false, "cancelled")})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `false`, string(mustField(t, raw, "success")))
	require.JSONEq(t, `"cancelled"`, string(mustField(t, raw, "error_code")))
	require.NotContains(t, sent, "error_message", "a cancel that said nothing adds no message")
}

func TestAFailedModelCallSaysWhatTheProviderAnswered(t *testing.T) {
	failed := flowCall(false, "create_failed")
	failed.ErrorMessage = `POST "https://gemma.example/v1/chat/completions": 502 Bad Gateway : failed to connect to local service`
	sent, ok := toSessionFrame(agent.ModelCall{CallTiming: failed})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `"create_failed"`, string(mustField(t, raw, "error_code")))
	require.JSONEq(t, `"POST \"https://gemma.example/v1/chat/completions\": 502 Bad Gateway : failed to connect to local service"`,
		string(mustField(t, raw, "error_message")))
}

func TestAServedModelCallCarriesNoMessageWhateverItsTimingHeld(t *testing.T) {
	served := flowCall(true, "")
	served.ErrorMessage = "a failure the provider recovered from"
	sent, ok := toSessionFrame(agent.ModelCall{CallTiming: served})

	require.True(t, ok)
	require.NotContains(t, sent, "error_message")
	require.NotContains(t, sent, "error_code")
}

// timelineCall is the one model call a timeline lists for a turn that made only the request given.
func timelineCall(t *testing.T, request store.Request) []byte {
	t.Helper()
	latency := 80.0
	request.TurnID, request.OperationID, request.Purpose = "turn-1", "op-1", "flow"
	request.StartedAt = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	request.Provider, request.Model, request.LatencyMs = "stub", "fast", &latency
	request.InputTokens, request.OutputTokens = 10, 2
	timeline := buildCallTimeline([]store.Turn{{TurnID: "turn-1"}}, nil, []store.Request{request}, nil)
	require.Len(t, timeline, 1)
	require.NotNil(t, timeline[0].ModelCalls)
	raw, err := json.Marshal(*timeline[0].ModelCalls)
	require.NoError(t, err)
	return raw
}

func TestAServedModelCallIsTheTimelineEntryItAlwaysWas(t *testing.T) {
	// The bytes base 7b510a431 lists for this request.
	require.Equal(t, `[{"input_tokens":10,"model":"fast","operation_id":"op-1","output_tokens":2,"provider":"stub","purpose":"flow","started_at":"2026-10-20T12:00:00Z","success":true,"ttft_ms":80}]`,
		string(timelineCall(t, store.Request{Success: true})))
}

func TestACancelledModelCallOnTheTimelineSaysWhyAndWhatItCost(t *testing.T) {
	raw := timelineCall(t, store.Request{Success: false, ErrorCode: store.ErrorCancelled})

	require.JSONEq(t, `[{"input_tokens":10,"model":"fast","operation_id":"op-1","output_tokens":2,"provider":"stub","purpose":"flow","started_at":"2026-10-20T12:00:00Z","success":false,"error_code":"cancelled","ttft_ms":80}]`,
		string(raw))
}

func TestAFailedModelCallOnTheTimelineSaysWhatTheProviderAnswered(t *testing.T) {
	raw := timelineCall(t, store.Request{Success: false, ErrorCode: "create_failed",
		ErrorMessage: "502 Bad Gateway : failed to connect to local service"})

	require.JSONEq(t, `[{"input_tokens":10,"model":"fast","operation_id":"op-1","output_tokens":2,"provider":"stub","purpose":"flow","started_at":"2026-10-20T12:00:00Z","success":false,"error_code":"create_failed","error_message":"502 Bad Gateway : failed to connect to local service","ttft_ms":80}]`,
		string(raw))
}

func TestASpeakingFrameSaysWhatStartedBeingHeardAndWhen(t *testing.T) {
	at := time.Date(2026, 10, 22, 9, 30, 0, 123456789, time.UTC)

	sent, ok := toSessionFrame(agent.Speaking{TurnID: "turn-1", SynthesisID: "turn-1#0", Text: "Hello there.", At: at})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `{"at":"2026-10-22T09:30:00.123456789Z","delay_ms":0,"synthesis_id":"turn-1#0","text":"Hello there.","turn_id":"turn-1","type":"speaking"}`,
		string(raw))
}

func TestASpeakingFrameReportedBeforeTheTrackGotToItSaysHowLongUntilItIsHeard(t *testing.T) {
	at := time.Date(2026, 10, 22, 9, 30, 0, 0, time.UTC)

	sent, ok := toSessionFrame(agent.Speaking{TurnID: "turn-1", SynthesisID: "turn-1#1", Text: "Four.", At: at, DelayMs: 640})

	require.True(t, ok)
	require.Equal(t, 640.0, sent["delay_ms"])
}

func TestAnInterruptedFrameSaysHowMuchOfTheUtteranceCutWasHeard(t *testing.T) {
	sent, ok := toSessionFrame(agent.Interrupted{TurnID: "turn-1", SynthesisID: "turn-1#2", HeardMs: 420})

	require.True(t, ok)
	require.Equal(t, "turn-1#2", sent["synthesis_id"])
	require.Equal(t, 420.0, sent["heard_ms"])

	unheard, ok := toSessionFrame(agent.Interrupted{TurnID: "turn-2"})

	require.True(t, ok)
	require.NotContains(t, unheard, "heard_ms", "nothing heard is not zero heard, so a client keeps its own count")
	require.NotContains(t, unheard, "synthesis_id")
}

func TestASpokeFrameCarriesTheCharactersSynthesisedAndTheUtterance(t *testing.T) {
	sent, ok := toSessionFrame(agent.Spoke{TurnID: "turn-1", SynthesisID: "turn-1#0", Characters: 12, AudioDurationMs: 900, TimeToFirstByteMs: 140})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `{"audio_duration_ms":900,"characters":12,"synthesis_id":"turn-1#0","time_to_first_byte_ms":140,"turn_id":"turn-1","type":"spoke"}`,
		string(raw))
}

func TestASpeakingFrameSaysWhereItsUtteranceIsInTheReplysMessage(t *testing.T) {
	at := time.Date(2026, 10, 22, 9, 30, 0, 0, time.UTC)

	sent, ok := toSessionFrame(agent.Speaking{TurnID: "turn-1", SynthesisID: "turn-1#1",
		Text: "Your card ends in last four digits, 1234.", Message: &agent.MessageSpan{Start: 6, End: 39}, At: at})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.Equal(t, `{"at":"2026-10-22T09:30:00Z","delay_ms":0,"message_end":39,"message_start":6,"synthesis_id":"turn-1#1","text":"Your card ends in last four digits, 1234.","turn_id":"turn-1","type":"speaking"}`,
		string(raw))
}

func TestASpokeFrameSaysWhereAllOfItsUtteranceIsInTheReplysMessage(t *testing.T) {
	sent, ok := toSessionFrame(agent.Spoke{TurnID: "turn-1", SynthesisID: "turn-1", Characters: 48, AudioDurationMs: 2900,
		Message: &agent.MessageSpan{End: 41}})

	require.True(t, ok)
	require.Equal(t, 0, sent["message_start"])
	require.Equal(t, 41, sent["message_end"])
}

func TestAnInterruptedFrameSaysWhereTheUtteranceCutIsInTheReplysMessage(t *testing.T) {
	sent, ok := toSessionFrame(agent.Interrupted{TurnID: "turn-1", SynthesisID: "turn-1#2", HeardMs: 420,
		Message: &agent.MessageSpan{Start: 39, End: 70}})

	require.True(t, ok)
	require.Equal(t, 39, sent["message_start"])
	require.Equal(t, 70, sent["message_end"])
}

func TestFramesOfAnUtteranceWithNoKnownPlaceInTheMessageLeaveItOut(t *testing.T) {
	// A client reading a router before message offsets counts the voice's characters, and
	// one with nothing to go by here does the same.
	for _, event := range []agent.Event{
		agent.Speaking{TurnID: "turn-1", SynthesisID: "turn-1", Text: "Hi."},
		agent.Spoke{TurnID: "turn-1", SynthesisID: "turn-1", Characters: 3},
		agent.Interrupted{TurnID: "turn-1"},
	} {
		sent, ok := toSessionFrame(event)

		require.True(t, ok)
		require.NotContains(t, sent, "message_start")
		require.NotContains(t, sent, "message_end")
	}
}

func TestACallTheCallerAlreadyAllowedSaysSoOnBothSockets(t *testing.T) {
	asked, ok := toSessionFrame(session.ToolCall{ID: "call-1", Name: "book_flight", Arguments: `{}`, Run: true, Approved: true})
	require.True(t, ok)
	require.Equal(t, true, asked["approved"])

	plain, ok := toSessionFrame(session.ToolCall{ID: "call-2", Name: "book_flight", Arguments: `{}`, Run: true})
	require.True(t, ok)
	require.NotContains(t, plain, "approved", "a call nobody was asked about carries no approval")

	require.Equal(t, true, toolCallFrame(dispatch.ToolCall{ID: "call-1", Name: "book_flight", Approved: true})["approved"])
	require.NotContains(t, toolCallFrame(dispatch.ToolCall{ID: "call-2", Name: "book_flight"}), "approved")
}

func TestASequencedEventIsItsOwnFrameWithACursor(t *testing.T) {
	sent, ok := toSessionFrame(session.Sequenced{Cursor: "a1b2.7", Event: agent.ResponseDelta{TurnID: "turn-1", Text: "Hel"}})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"response_delta","turn_id":"turn-1","text":"Hel","cursor":"a1b2.7"}`, string(raw))
}

func TestAReplysThinkingReachesTheSocketUnderItsTurn(t *testing.T) {
	// An incognito session keeps no Chat message to stream the thinking into, so the socket
	// is the only place a client sees it.
	sent, ok := toSessionFrame(agent.ReasoningDelta{TurnID: "turn-1", Text: "The user wants Lisbon."})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"reasoning_delta","turn_id":"turn-1","text":"The user wants Lisbon."}`, string(raw))
}

func TestAResumedFrameCarriesTheReceiptOfTheCommandAskedAfter(t *testing.T) {
	receipt := conversation.CommandReceipt{CommandID: "command-1", UserMessageID: "command-1", AssistantMessageID: "reply-1", State: "interrupted"}

	sent, ok := toSessionFrame(session.Resumed{Cursor: "a1b2.0", Complete: false, Command: &receipt})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"resumed","cursor":"a1b2.0","complete":false,"command":{"request_id":"command-1",
		"user_message_id":"command-1","assistant_message_id":"reply-1","state":"interrupted","duplicate":false}}`, string(raw))
}

func TestOnlyAResumableSocketIsToldTheRouterIsRestarting(t *testing.T) {
	halted := func() bool { return true }

	code, reason := resolveEnding(resuming{resumable: true}, halted)()
	plain, _ := resolveEnding(resuming{}, halted)()

	require.Equal(t, websocket.CloseServiceRestart, code)
	require.Equal(t, "router restarting", reason)
	require.Equal(t, websocket.CloseNormalClosure, plain, "a socket that never asked to resume is closed the way it always was")
}

func TestAResumableSocketWhoseSessionEndedIsToldItEnded(t *testing.T) {
	code, _ := resolveEnding(resuming{resumable: true}, func() bool { return false })()

	require.Equal(t, websocket.CloseNormalClosure, code)
}

// injection is the failure a response the prompt injection screen refused settles with.
var injection = fmt.Errorf("%w: instruction_override", policy.ErrPromptInjection)

// marshalled is a frame as the socket sends it.
func marshalled(t *testing.T, sent frame, ok bool) []byte {
	t.Helper()
	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	return raw
}

func TestAnErrorFrameForATurnTheScreenRefusedNamesTheRefusal(t *testing.T) {
	for name, err := range map[string]error{
		"as the screen gave it": injection,
		"wrapped on its way":    fmt.Errorf("agent: %w", injection),
	} {
		sent, ok := toSessionFrame(agent.Error{Err: err, Context: "llm"})
		raw := marshalled(t, sent, ok)
		require.JSONEq(t, `"prompt_injection"`, string(mustField(t, raw, "code")), name)
		require.JSONEq(t, `"invalid_request"`, string(mustField(t, raw, "error_type")), name)
		require.JSONEq(t, `"llm"`, string(mustField(t, raw, "context")), name)
		require.JSONEq(t, `"the prompt_injection screen found a prompt injection in the input"`, string(mustField(t, raw, "error")), name)
	}
}

func TestAnErrorFrameForAnImageTheScreenCannotReadSaysSo(t *testing.T) {
	unreadable := fmt.Errorf("%w: %w", policy.ErrPromptInjection, policy.ErrScreenImages)
	for name, err := range map[string]error{
		"as the screen gave it": unreadable,
		"wrapped on its way":    fmt.Errorf("agent: %w", unreadable),
	} {
		sent, ok := toSessionFrame(agent.Error{Err: err, Context: "llm"})
		raw := marshalled(t, sent, ok)
		require.JSONEq(t, `"prompt_injection"`, string(mustField(t, raw, "code")), name)
		require.JSONEq(t, `"invalid_request"`, string(mustField(t, raw, "error_type")), name)
		require.JSONEq(t, `"the prompt_injection screen cannot check images: `+
			`remove the images from the input or turn off prompt_injection in your policy"`, string(mustField(t, raw, "error")), name)
	}
}

func TestAnErrorFrameForATurnTheScreenCouldNotCheckNamesNoInjection(t *testing.T) {
	unchecked := fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked, policy.ErrScreenUnavailable)
	for name, err := range map[string]error{
		"as the screen gave it": unchecked,
		"wrapped on its way":    fmt.Errorf("agent: %w", unchecked),
		"beside a routing refusal of the classifier": fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked,
			fmt.Errorf("%w: it allows none of internalvendor/judge-model", routing.ErrModelNotAllowed)),
		"beside a request refusal of the classifier": fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked,
			routing.Refused(fmt.Errorf("routing: internalvendor/judge-model does not take realtime"))),
	} {
		sent, ok := toSessionFrame(agent.Error{Err: err, Context: "llm"})
		raw := marshalled(t, sent, ok)
		require.JSONEq(t, `"prompt_injection_unchecked"`, string(mustField(t, raw, "code")), name)
		require.JSONEq(t, `"unavailable"`, string(mustField(t, raw, "error_type")), name)
		require.JSONEq(t, strconv.Quote(screenUncheckedMessage), string(mustField(t, raw, "error")), name)
	}
}

func TestAnErrorFrameForAFailureTheCallerCannotCorrectSaysOnlySomethingWentWrong(t *testing.T) {
	const internal = `{"code":"internal_error","context":"llm","doc_url":"https://getstream.io/agents/docs/api/errors/#internal_error",` +
		`"error":"something went wrong","error_type":"internal","type":"error"}`
	for _, err := range []error{
		errors.New(`gemini: http 503: {"error":"backend unavailable"}`),
		errors.New("store: custom model: FATAL: sorry, too many clients already (SQLSTATE=53300)"),
		nil,
	} {
		sent, ok := toSessionFrame(agent.Error{Err: err, Context: "llm"})
		require.Equal(t, internal, string(marshalled(t, sent, ok)))
	}
}

func TestAnErrorFrameForARefusalTheCallerCanCorrectSaysIt(t *testing.T) {
	sent, ok := toSessionFrame(agent.Error{Err: routing.Refused(errors.New("routing: down/news does not take category")), Context: "llm"})

	require.Equal(t, `{"code":"invalid_request","context":"llm","doc_url":"https://getstream.io/agents/docs/api/errors/#invalid_request",`+
		`"error":"routing: down/news does not take category","error_type":"invalid_request","type":"error"}`, string(marshalled(t, sent, ok)))
}

func TestAnErrorFrameForAModelThatFailedIsModelFailed(t *testing.T) {
	failed := &llm.ProviderFailure{Err: errors.New(`gemini: http 503: {"error":"backend unavailable"}`), Transient: true}
	sent, ok := toSessionFrame(agent.Error{Err: fmt.Errorf("agent: %w", failed), Context: "llm"})

	require.Equal(t, `{"code":"model_failed","context":"llm","doc_url":"https://getstream.io/agents/docs/api/errors/#model_failed",`+
		`"error":"the model provider is unavailable or overloaded; try again shortly","error_type":"unavailable","type":"error"}`,
		string(marshalled(t, sent, ok)), "the kind of failure, never the provider's words")
}

// A failure the provider gave no kind for says only that something went wrong.
func TestAnErrorFrameForAModelThatFailedUnnamedSaysSomethingWentWrong(t *testing.T) {
	failed := &llm.ProviderFailure{Err: errors.New(`gemini: http 400: {"error":"invalid argument"}`)}
	sent, ok := toSessionFrame(agent.Error{Err: fmt.Errorf("agent: %w", failed), Context: "llm"})

	require.Equal(t, `{"code":"model_failed","context":"llm","doc_url":"https://getstream.io/agents/docs/api/errors/#model_failed",`+
		`"error":"something went wrong","error_type":"unavailable","type":"error"}`, string(marshalled(t, sent, ok)))
}

// Defect: an STT or a TTS provider that sends an error is reported as internal_error, a failure
// of the router.
func TestAnErrorFrameForASpeechProviderThatFailedIsModelFailed(t *testing.T) {
	failed := providerfailure.Wrap(errors.New("deepgram: NET-0001: no audio in 10 seconds"))
	for name, sent := range map[string]frame{
		"stt":     rendered(sttFrame(stt.Error{Err: failed, Context: "stream", Fatal: true})),
		"session": rendered(toSessionFrame(agent.Error{Err: fmt.Errorf("tts: %w", failed), Context: "tts"})),
	} {
		raw, err := json.Marshal(sent)
		require.NoError(t, err)
		require.JSONEq(t, `"model_failed"`, string(mustField(t, raw, "code")), name)
		require.JSONEq(t, `"unavailable"`, string(mustField(t, raw, "error_type")), name)
		require.JSONEq(t, `"something went wrong"`, string(mustField(t, raw, "error")), name)
	}
}

func TestAnErrorFrameForATurnStoppedForMoneyNamesTheMoneyCode(t *testing.T) {
	sent, ok := toSessionFrame(agent.Error{Err: fmt.Errorf("agent: %w", policy.Refusal(errcode.InsufficientCredits, false)), Context: "llm"})
	raw := marshalled(t, sent, ok)

	require.JSONEq(t, `"insufficient_credits"`, string(mustField(t, raw, "code")))
	require.JSONEq(t, `"payment_required"`, string(mustField(t, raw, "error_type")))
	require.JSONEq(t, `"https://getstream.io/agents/docs/api/errors/#insufficient_credits"`, string(mustField(t, raw, "doc_url")))
}

// Defect: a failed turn stores a code that is not the code of the error frame for the same
// failure, so a client that reads the turn later is told a different thing.
func TestAFailedTurnStoresTheCodeOfItsErrorFrame(t *testing.T) {
	for name, failure := range map[string]struct {
		err  error
		code string
	}{
		"screen unchecked": {fmt.Errorf("%w: %w: %w", policy.ErrPromptInjection, policy.ErrScreenUnchecked, policy.ErrScreenUnavailable),
			errcode.PromptInjectionUnchecked},
		"correctable tool call":    {harness.Correctable(errors.New("lookup: no order with ID \"o_1\"")), errcode.InvalidRequest},
		"money":                    {policy.Refusal(errcode.InsufficientCredits, false), errcode.InsufficientCredits},
		"daily quota":              {fmt.Errorf("%w: 50 messages a day", quota.ErrExhausted), errcode.RateLimited},
		"customer key unavailable": {routing.ErrCustomerKeyUnavailable, errcode.Unavailable},
		"call unchecked":           {store.ErrCallUnchecked, errcode.Unavailable},
		"tool not configured":      {session.ErrToolNotConfigured, errcode.ToolNotConfigured},
		"no memory":                {session.ErrNoMemory, errcode.NotConfigured},
		"session not configured":   {session.ErrNotConfigured, errcode.NotConfigured},
		"conversation not yours":   {conversation.ErrNotYours, errcode.NotFound},
		"conversation open":        {conversation.ErrAlreadyOpen, errcode.Conflict},
		"no video":                 {agent.ErrNoVideo, errcode.InvalidRequest},
		"unkept":                   {session.ErrNoStreamKeys, errcode.NotConfigured},
		"caller mistake":           {routing.Refused(errors.New("routing: down/news does not take category")), errcode.InvalidRequest},
		"prompt injection":         {injection, errcode.PromptInjection},
		"screen images":            {fmt.Errorf("%w: %w", policy.ErrPromptInjection, policy.ErrScreenImages), errcode.PromptInjection},
		"model":                    {&llm.ProviderFailure{Err: errors.New("gemini: http 503"), Transient: true}, errcode.ModelFailed},
		"model refused a request":  {&llm.CallFailure{Err: errors.New("POST: 429"), Status: 429, Code: "insufficient_quota"}, errcode.ModelFailed},
		"speech provider":          {providerfailure.Wrap(errors.New("deepgram: NET-0001")), errcode.ModelFailed},
		"vendors":                  {routing.ErrVendorsFailed, errcode.ModelFailed},
		"deadline":                 {context.DeadlineExceeded, errcode.ModelFailed},
		"network":                  {&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, errcode.Unavailable},
		"database":                 {fmt.Errorf("store: save turn: %w", driver.ErrBadConn), errcode.Unavailable},
		"other":                    {errors.New("agent: a broken invariant"), errcode.InternalError},
	} {
		turn := agent.Error{Err: fmt.Errorf("agent: %w", failure.err), Context: "llm"}

		require.Equal(t, failure.code, socketFailure(turn.Err).Code, name)
		require.Equal(t, failure.code, session.FailureCode(turn.Err), name)
	}
}

func TestEveryErrorFrameCarriesACodeATypeAndADocURL(t *testing.T) {
	failed := errors.New("vendor: connection reset")
	for name, sent := range map[string]frame{
		"session": rendered(toSessionFrame(agent.Error{Err: failed, Context: "llm"})),
		"stt":     rendered(sttFrame(stt.Error{Err: failed, Context: "stream", Fatal: true})),
		"llm":     rendered(llmFrame(llm.ResponseFailed{ResponseID: "r1", Err: failed, Context: "stream", Fatal: true})),
	} {
		raw, err := json.Marshal(sent)
		require.NoError(t, err)
		require.JSONEq(t, `"internal_error"`, string(mustField(t, raw, "code")), name)
		require.JSONEq(t, `"internal"`, string(mustField(t, raw, "error_type")), name)
		require.JSONEq(t, `"https://getstream.io/agents/docs/api/errors/#internal_error"`, string(mustField(t, raw, "doc_url")), name)
		require.NotEmpty(t, mustField(t, raw, "context"), name)
	}
}

func TestAToolThatRanWithoutAnErrorSaysNoError(t *testing.T) {
	sent, ok := toSessionFrame(agent.ToolRan{ID: "call-1", Tool: "lookup", Result: "found"})
	raw := marshalled(t, sent, ok)

	require.JSONEq(t, `""`, string(mustField(t, raw, "error")))
}

// rendered returns the frame that a frame function makes of an event. It panics when the
// function makes no frame.
func rendered(sent frame, ok bool) frame {
	if !ok {
		panic("the event renders no frame")
	}
	return sent
}

func TestAFailureFrameNeverCarriesACredentialARefusalEchoed(t *testing.T) {
	token := "sk-test-" + rand.Text()
	echoed := routing.Refused(errors.New("routing: unknown target \"x\"\nAuthorization: Bearer " + token))
	for name, event := range map[string]session.Event{
		"error":        agent.Error{Err: echoed, Context: "llm"},
		"task settled": agent.TaskSettled{Err: echoed},
		"tool ran":     agent.ToolRan{Err: echoed},
	} {
		sent, ok := toSessionFrame(event)
		raw := marshalled(t, sent, ok)
		require.NotContains(t, string(raw), token, name)
		require.Contains(t, string(raw), `routing: unknown target \"x\"`, name)
	}
}

func TestAnLLMSocketErrorForARefusedResponseNamesTheRefusal(t *testing.T) {
	sent, ok := llmFrame(llm.ResponseFailed{ResponseID: "r1", Err: injection, Context: "stream"})
	raw := marshalled(t, sent, ok)

	require.JSONEq(t, `"prompt_injection"`, string(mustField(t, raw, "code")))
	require.JSONEq(t, `"r1"`, string(mustField(t, raw, "id")))
	require.JSONEq(t, `"the prompt_injection screen found a prompt injection in the input"`, string(mustField(t, raw, "error")))
}

func TestAnLLMSocketErrorForAProviderFailureSaysNothingOfIt(t *testing.T) {
	sent, ok := llmFrame(llm.ResponseFailed{ResponseID: "r1", Err: errors.New("unauthorized"), Context: "stream"})

	require.Equal(t, `{"code":"internal_error","context":"stream","doc_url":"https://getstream.io/agents/docs/api/errors/#internal_error",`+
		`"error":"something went wrong","error_type":"internal","fatal":false,"id":"r1","type":"error"}`,
		string(marshalled(t, sent, ok)))
}

func TestAUIDeltaFrameCarriesTheTurnFormatAndChunk(t *testing.T) {
	sent, ok := toSessionFrame(agent.UIDelta{TurnID: "turn-1", Format: "openui", Mode: "replace", Delta: "root = Card([hdr])"})

	require.Equal(t, `{"delta":"root = Card([hdr])","format":"openui","turn_id":"turn-1","type":"ui_delta"}`,
		string(marshalled(t, sent, ok)))
}

func TestAUIPatchAndVersionAreIncludedWhenPresent(t *testing.T) {
	delta, ok := toSessionFrame(agent.UIDelta{TurnID: "turn-2", Format: "openui", Version: "1.1", Mode: "patch", Delta: "$party = 4"})
	require.Equal(t, `{"delta":"$party = 4","format":"openui","mode":"patch","turn_id":"turn-2","type":"ui_delta","version":"1.1"}`,
		string(marshalled(t, delta, ok)))

	completed, ok := toSessionFrame(agent.UICompleted{TurnID: "turn-2", Format: "openui", Version: "1.1", Mode: "patch", Content: "$party = 4"})
	require.Equal(t, `{"content":"$party = 4","format":"openui","mode":"patch","turn_id":"turn-2","type":"ui_completed","version":"1.1"}`,
		string(marshalled(t, completed, ok)))
}

// pauseFloorCheck and overAgentFloorCheck are chorus-asr checks as a call keeps them: one at a
// pause that ended the turn, with the tool the caller wants, and one over the agent, which has
// no pause and no point.
func pauseFloorCheck(at time.Time) store.FloorCheck {
	paused := 600.0
	return store.FloorCheck{
		At: at, Kind: store.FloorCheckPause, PausedMs: &paused,
		Options: []store.FloorOption{{Option: "respond", Probability: 0.91}, {Option: "wait", Probability: 0.07},
			{Option: "clarify", Probability: 0.000001}, {Option: "ignore", Probability: 0.02}},
		Ruling: store.FloorRuling{Disposition: "respond", Floor: "continue", Tool: "get_weather"},
		Acted:  true, LatencyMs: 38.2, Point: "preset:balanced",
	}
}

func overAgentFloorCheck(at time.Time) store.FloorCheck {
	return store.FloorCheck{
		At: at, Kind: store.FloorCheckOverAgent,
		Options: []store.FloorOption{{Option: "stop", Probability: 0.7}, {Option: "shorten", Probability: 0.2},
			{Option: "continue", Probability: 0.1}, {Option: "ignore", Probability: 0}},
		Ruling: store.FloorRuling{Disposition: "respond", Floor: "stop", Cannot: true},
		Acted:  false, LatencyMs: 44,
	}
}

// floorChecked is a check as call-1's record keeps it, about turn.
func floorChecked(turn string, check store.FloorCheck) store.CallEvent {
	return store.CallEvent{CallID: "call-1", At: check.At, Kind: "floor_check", TurnID: turn, FloorCheck: &check}
}

// A call's checks join the turn each names, a reply's late checks included, and a check that
// names none, or a turn with no entry, joins the first turn that began after it.
func TestATimelineEntryCarriesTheFloorChecksOfItsTurn(t *testing.T) {
	start := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	turns := []store.Turn{
		{TurnID: "turn-1", StartedAt: start.Add(time.Second)},
		{TurnID: "turn-2", StartedAt: start.Add(5 * time.Second)},
		{TurnID: "turn-3", StartedAt: start.Add(8 * time.Second)},
	}
	checks := []store.CallEvent{
		floorChecked("", pauseFloorCheck(start.Add(500*time.Millisecond))),
		floorChecked("superseded", pauseFloorCheck(start.Add(4*time.Second))),
		floorChecked("turn-1", overAgentFloorCheck(start.Add(6*time.Second))),
		floorChecked("", pauseFloorCheck(start.Add(9*time.Second))),
	}

	timeline := buildCallTimeline(turns, nil, nil, checks)

	raw, err := json.Marshal(timeline[0])
	require.NoError(t, err)
	require.JSONEq(t, `[
		{"at":"2026-01-02T10:00:00.5Z","kind":"pause","paused_ms":600,
		 "options":[{"option":"respond","probability":0.91},{"option":"wait","probability":0.07},
		            {"option":"clarify","probability":0.000001},{"option":"ignore","probability":0.02}],
		 "ruling":{"disposition":"respond","floor":"continue","tool":"get_weather"},
		 "acted":true,"latency_ms":38.2,"point":"preset:balanced"},
		{"at":"2026-01-02T10:00:06Z","kind":"over_agent",
		 "options":[{"option":"stop","probability":0.7},{"option":"shorten","probability":0.2},
		            {"option":"continue","probability":0.1},{"option":"ignore","probability":0}],
		 "ruling":{"disposition":"respond","floor":"stop","cannot":true},
		 "acted":false,"latency_ms":44}
	]`, string(mustField(t, raw, "floor_checks")), "the pause that led to it and the check over its reply after turn-2 began, as the router got them")
	require.Len(t, *timeline[1].FloorChecks, 1, "words let go of lead to the next turn")
	require.Nil(t, timeline[2].FloorChecks, "a check after the last turn began leads to none yet")
	raw, err = json.Marshal(timeline[2])
	require.NoError(t, err)
	require.NotContains(t, string(raw), "floor_checks")
}

// A check joins only a turn of its own call, though an agent's turns of a call that overlaps
// it are read with them; and a check while the agent talked joins only the reply it names.
func TestATimelineJoinsOnlyItsOwnCallsFloorChecks(t *testing.T) {
	start := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	turns := []store.Turn{
		{TurnID: "other-1", CallID: "call-2", StartedAt: start.Add(time.Second)},
		{TurnID: "turn-1", CallID: "call-1", StartedAt: start.Add(2 * time.Second)},
	}
	other := floorChecked("other-1", overAgentFloorCheck(start))
	other.CallID = "call-2"
	checks := []store.CallEvent{
		floorChecked("", pauseFloorCheck(start.Add(500*time.Millisecond))),
		floorChecked("other-1", overAgentFloorCheck(start.Add(600*time.Millisecond))),
		floorChecked("", overAgentFloorCheck(start.Add(700*time.Millisecond))),
	}

	timeline := buildCallTimeline(turns, nil, nil, checks)

	require.Nil(t, timeline[0].FloorChecks, "call-2's turn takes none of call-1's checks, though one names it")
	require.Len(t, *timeline[1].FloorChecks, 1, "the pause, not the check over a reply it does not name")
	require.Equal(t, FloorCheckKindPause, (*timeline[1].FloorChecks)[0].Kind)

	timeline = buildCallTimeline(turns, nil, nil, []store.CallEvent{other})
	require.Len(t, *timeline[0].FloorChecks, 1, "call-2's own")
}

// A turn carries its latest 40 checks, oldest first.
func TestATimelineEntryCarriesItsLatestFortyFloorChecks(t *testing.T) {
	start := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	var checks []store.CallEvent
	for i := range 45 {
		checks = append(checks, floorChecked("turn-1", overAgentFloorCheck(start.Add(time.Duration(44-i)*time.Second))))
	}

	timeline := buildCallTimeline([]store.Turn{{TurnID: "turn-1", StartedAt: start}}, nil, nil, checks)

	kept := *timeline[0].FloorChecks
	require.Len(t, kept, 40)
	for i, check := range kept {
		require.Equal(t, start.Add(time.Duration(5+i)*time.Second), check.At)
	}
}

// The live account of a turn's checks is its turn frame, as a timeline entry has them; an
// agent without chorus-asr floor control sends the frame it always did.
func TestATurnFrameCarriesItsFloorChecksAsTheTimelineDoes(t *testing.T) {
	at := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	sent, ok := toSessionFrame(agent.Turn{TurnID: "turn-1", FloorChecks: []store.FloorCheck{overAgentFloorCheck(at)}})

	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	entry, err := json.Marshal([]FloorCheck{toFloorCheck(overAgentFloorCheck(at))})
	require.NoError(t, err)
	require.JSONEq(t, string(entry), string(mustField(t, raw, "floor_checks")))

	plain, ok := toSessionFrame(agent.Turn{TurnID: "turn-2"})
	require.True(t, ok)
	raw, err = json.Marshal(plain)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "floor_checks")
}

// A screened turn's check reads the same on its turn frame and on its timeline entry; what a
// check did not produce is absent, not zero.
func TestATurnCarriesItsGuardrailCheckOnItsFrameAndItsTimelineEntry(t *testing.T) {
	probability, threshold := 0.07, 0.6
	check := store.GuardrailCheck{
		Kind: "llm", Model: "openai/gpt-5-nano", Probability: &probability, Threshold: &threshold,
		Allowed: true, LatencyMs: 142.5, HeldMs: 12, Mode: "parallel",
	}
	const wire = `{"kind":"llm","model":"openai/gpt-5-nano","probability":0.07,"threshold":0.6,
		"allowed":true,"latency_ms":142.5,"held_ms":12,"mode":"parallel"}`

	sent, ok := toSessionFrame(agent.Turn{TurnID: "turn-1", Guardrail: &check})
	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, wire, string(mustField(t, raw, "guardrail")))

	stored, err := json.Marshal(store.Turn{TurnID: "turn-1", Guardrail: &check})
	require.NoError(t, err)
	require.JSONEq(t, wire, string(mustField(t, stored, "guardrail")))
	var row store.Turn
	require.NoError(t, json.Unmarshal(stored, &row))

	raw, err = json.Marshal(buildCallTimeline([]store.Turn{row}, nil, nil, nil)[0])
	require.NoError(t, err)
	require.JSONEq(t, wire, string(mustField(t, raw, "guardrail")))
}

// Defect: a decision model's check named the model behind it (typesafe/jev-1.14.0) on the turn
// frame, which reaches end users, and on the timeline. Both name the check instead, and the
// stored row keeps the model for support.
func TestADecisionModelCheckIsNamedForWhatItDidAndItsRowKeepsItsModel(t *testing.T) {
	probability, threshold := 0.07, 0.6
	check := store.GuardrailCheck{
		Kind: "decision_model", Model: "typesafe/jev-1.14.0", Probability: &probability, Threshold: &threshold,
		Allowed: true, LatencyMs: 142.5, Mode: "blocking",
	}
	const wire = `{"kind":"decision_model","label":"Guardrail and turn-taking checks","probability":0.07,
		"threshold":0.6,"allowed":true,"latency_ms":142.5,"mode":"blocking"}`

	sent, ok := toSessionFrame(agent.Turn{TurnID: "turn-1", Guardrail: &check})
	require.True(t, ok)
	raw, err := json.Marshal(sent)
	require.NoError(t, err)
	require.JSONEq(t, wire, string(mustField(t, raw, "guardrail")))
	require.NotContains(t, string(raw), "jev")

	stored, err := json.Marshal(store.Turn{TurnID: "turn-1", Guardrail: &check})
	require.NoError(t, err)
	var row store.Turn
	require.NoError(t, json.Unmarshal(stored, &row))
	require.Equal(t, "typesafe/jev-1.14.0", row.Guardrail.Model)

	raw, err = json.Marshal(buildCallTimeline([]store.Turn{row}, nil, nil, nil)[0])
	require.NoError(t, err)
	require.JSONEq(t, wire, string(mustField(t, raw, "guardrail")))
}

// A failed check has no probability, and a webhook's neither that nor a model or threshold:
// sent as zero, either would read as a model sure the turn was harmless.
func TestAGuardrailCheckLeavesOutWhatItDidNotProduce(t *testing.T) {
	threshold := 0.6
	failed, err := json.Marshal(toGuardrailCheck(store.GuardrailCheck{
		Kind: "decision_model", Threshold: &threshold, Allowed: true, LatencyMs: 2000, Mode: "blocking", Failed: true,
	}))
	require.NoError(t, err)
	require.JSONEq(t, `{"kind":"decision_model","label":"Guardrail and turn-taking checks","threshold":0.6,"allowed":true,"latency_ms":2000,"mode":"blocking","failed":true}`, string(failed))

	webhook, err := json.Marshal(toGuardrailCheck(store.GuardrailCheck{Kind: "webhook", Allowed: false, LatencyMs: 80, Mode: "parallel"}))
	require.NoError(t, err)
	require.JSONEq(t, `{"kind":"webhook","allowed":false,"latency_ms":80,"mode":"parallel"}`, string(webhook))

	plain, ok := toSessionFrame(agent.Turn{TurnID: "turn-2"})
	require.True(t, ok)
	raw, err := json.Marshal(plain)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "guardrail")
}

func TestOptionalTranscriptAnchoringAndReplaceFieldsAreOmittedWhenUnset(t *testing.T) {
	plainReply, ok := toSessionFrame(agent.Responding{TurnID: "r1"})
	require.True(t, ok)
	require.NotContains(t, plainReply, "in_reply_to")

	anchoredReply, ok := toSessionFrame(agent.Responding{TurnID: "r1", InReplyTo: "line-1"})
	require.True(t, ok)
	require.Equal(t, "line-1", anchoredReply["in_reply_to"])

	appendDelta, ok := toSessionFrame(agent.ResponseDelta{TurnID: "r1", Text: "hi"})
	require.True(t, ok)
	require.NotContains(t, appendDelta, "replace")
	require.NotContains(t, appendDelta, "revision")

	replaceDelta, ok := toSessionFrame(agent.ResponseDelta{TurnID: "r1", Text: "hi", Replace: true, Revision: 3})
	require.True(t, ok)
	require.Equal(t, true, replaceDelta["replace"])
	require.Equal(t, 3, replaceDelta["revision"])
}
