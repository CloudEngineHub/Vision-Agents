package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
	"github.com/GetStream/Vision-Agents/acceleration/internal/routing"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stt"
)

// Messages of the lines that tie a call's turns, tools and utterances together.
const (
	turnTiming  = "voice turn timing"
	toolBack    = "a tool call came back"
	tookSpeech  = "the voice took an utterance"
	spokeSpeech = "finished speaking"
	choseLine   = "saying a line the agent chose"
)

// waitsOnATool has the caller ask for an order, the model reach for a tool without a word, a
// hold line said while the tool runs, and the answer once it is released.
func (s *AgentSuite) waitsOnATool() { s.waitsOnAToolAsked(nil) }

// waitsOnAToolAsked is waitsOnATool with the caller's question asked by ask, a settled turn
// the transcriber reports when it is nil.
func (s *AgentSuite) waitsOnAToolAsked(ask func(stt.Participant, string)) {
	s.ownsTools("")
	s.join(false)
	runner := &holdingTool{began: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(runner.release) })
	defer release()
	s.agent.options.ToolRunner = runner
	s.model.reply = []string{}
	s.model.then = []string{"It ships tomorrow."}
	s.model.composes = []string{"Pulling up order twelve now."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	participant := stt.Participant{ID: "alice"}
	if ask == nil {
		s.speak(participant)
		ask = s.says
	}

	ask(participant, "where is my order")

	s.eventually(func() bool { return s.spokenText("Pulling up order twelve now.") }, "the hold line was never said")
	release()
	s.eventually(func() bool { return countOf[Spoke](s.reported()) == 2 }, "the answer never followed the hold line")
}

// voiceRequests is what the agent sent the voice, each as the kind of turn its id names,
// its text and whether it closed the utterance.
func (s *AgentSuite) voiceRequests() []string {
	var sent []string
	for _, request := range s.voice.spoken() {
		kind := strings.TrimRight(request.ID[:strings.IndexAny(request.ID, "0123456789")], "-")
		sent = append(sent, fmt.Sprintf("%s|%s|%t", kind, request.Text, request.Final))
	}
	return sent
}

// callerTurn is the turn id the agent answered the caller's words with. It waits, because a
// log line can be written before the collector has drained the Responding sent ahead of it.
func (s *AgentSuite) callerTurn() string {
	s.eventually(func() bool { return countOf[Responding](s.reported()) > 0 }, "the caller was never answered")
	responding, _ := firstOf[Responding](s.reported())
	return responding.TurnID
}

// loggedOnce waits for one record with message and returns it.
func (s *AgentSuite) loggedOnce(message string) map[string]any {
	s.eventually(func() bool { return len(s.logs.records(message)) == 1 }, "never logged: "+message)
	return s.logs.records(message)[0]
}

// byKind is the records with message for the turns of kind.
func byKind(records []map[string]any, kind string) []map[string]any {
	var found []map[string]any
	for _, record := range records {
		if record["kind"] == kind {
			found = append(found, record)
		}
	}
	return found
}

// histogramOf reads one series of a histogram from the default registry: how many samples
// it has, and how many of them were above one.
func histogramOf(name, label, value string) (samples, aboveOne uint64) {
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		panic(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, pair := range metric.GetLabel() {
				if pair.GetName() != label || pair.GetValue() != value {
					continue
				}
				histogram := metric.GetHistogram()
				for _, bucket := range histogram.GetBucket() {
					if bucket.GetUpperBound() == 1 {
						return histogram.GetSampleCount(), histogram.GetSampleCount() - bucket.GetCumulativeCount()
					}
				}
				return histogram.GetSampleCount(), 0
			}
		}
	}
	return 0, 0
}

func (s *AgentSuite) TestWhatIsSaidAroundAToolIsSaidAsBefore() {
	s.waitsOnATool()

	// Probed on 7bf225e2b, before turns were linked and tool calls logged.
	s.Equal([]string{"back|Pulling up order twelve now.|true", "tool|It ships tomorrow.|true"}, s.voiceRequests())
}

// Acting on chorus-asr while another transcriber writes the callers' words, the line said while
// the tool runs is the agent's own turn, as acting with chorus-asr's.
func (s *AgentSuite) TestWhatIsSaidAroundAToolActingWithAnotherTranscriberIsTheAgentsOwnTurn() {
	s.floorRules(endsAtOnce)
	s.waitsOnAToolAsked(s.asksOverTheFloor)

	s.Equal([]string{"own|Pulling up order twelve now.|true", "tool|It ships tomorrow.|true"}, s.voiceRequests())
}

// Acting on chorus-asr, the line said while the tool runs is the agent's own turn, which a
// caller talking over it stops, rather than a murmur's.
func (s *AgentSuite) TestWhatIsSaidAroundAToolActingOnChorusASRIsTheAgentsOwnTurn() {
	s.actsOnChorusASR()
	s.waitsOnATool()

	s.Equal([]string{"own|Pulling up order twelve now.|true", "tool|It ships tomorrow.|true"}, s.voiceRequests())
}

func (s *AgentSuite) TestATurnTheAgentStartedNamesTheCallerTurnItFollows() {
	s.logs = &logLines{}
	s.waitsOnATool()

	s.eventually(func() bool { return len(s.logs.records(turnTiming)) == 2 }, "both turns were never measured")
	timings := s.logs.records(turnTiming)
	callers, tools := byKind(timings, kindCaller), byKind(timings, kindTool)
	s.Require().Len(callers, 1)
	s.Require().Len(tools, 1)
	s.Equal(s.callerTurn(), callers[0]["turn"])
	s.Empty(callers[0]["parent"], "a caller turn follows nothing")
	s.Equal(s.callerTurn(), tools[0]["parent"])
}

func (s *AgentSuite) TestAToolCallIsLoggedWhenItComesBack() {
	s.logs = &logLines{}
	s.callID = "default:room-7"
	before, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "ok")
	s.waitsOnATool()

	back := s.loggedOnce(toolBack)
	s.Equal("INFO", back["level"])
	s.Equal("lookup_order", back["tool"])
	s.Equal("call-1", back["tool_call"])
	s.Equal([]int{1}, s.logs.keyCounts(toolBack, "call"), "the tool call is not a second call key")
	s.Equal("default:room-7", back["call"], "call is the call the session serves")
	s.Equal(s.callerTurn(), back["turn"])
	s.Equal("ok", back["outcome"])
	s.Contains(back, "duration_ms")
	s.NotContains(back, "arguments", "what a caller's tool is given is theirs")
	s.NotContains(back, "result", "what a caller's tool returns is theirs")
	s.Equal("acme", back["app_id"], "the app is named as the model call line names it")
	s.Equal([]int{1}, s.logs.keyCounts(toolBack, "app_id"), "the session logger's app is the line's only one")
	s.NotContains(back, "customer")
	s.Equal(s.agentID, back["agent_id"])
	s.Equal(true, back["success"])
	s.Equal("", back["error_code"])
	s.NotContains(back, "error", "a call that answered says no error")
	s.NotContains(back, "connector", "a caller's tool belongs to no connector")
	after, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "ok")
	s.Equal(before+1, after)
}

func (s *AgentSuite) TestAToolThatFailedIsLoggedAsAnError() {
	s.logs = &logLines{}
	before, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "error")
	s.ownsTools("")
	s.runner.err = errors.New("stub: the order service is down")
	s.join(false)
	s.model.reply = []string{"Let me check."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "where is my order")

	back := s.loggedOnce(toolBack)
	s.Equal("error", back["outcome"])
	s.Equal(false, back["success"])
	s.Equal("error", back["error_code"])
	s.Equal("stub: the order service is down", back["error"])
	after, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "error")
	s.Equal(before+1, after)
}

// failsWith has the caller ask for an order and the tool fail with err.
func (s *AgentSuite) failsWith(err error) map[string]any {
	s.logs = &logLines{}
	s.ownsTools("")
	s.runner.err = err
	s.join(false)
	s.model.reply = []string{"Let me check."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "where is my order")

	return s.loggedOnce(toolBack)
}

func (s *AgentSuite) TestAToolThatRanOutOfTimeIsLoggedAsATimeout() {
	back := s.failsWith(fmt.Errorf("stub: lookup_order did not answer within 30s: %w", context.DeadlineExceeded))

	s.Equal("error", back["outcome"])
	s.Equal(false, back["success"])
	s.Equal("timeout", back["error_code"])
	s.Equal("stub: lookup_order did not answer within 30s: context deadline exceeded", back["error"])
}

// A failure's words go in cut as a stored error is: a tool can fail with a whole page.
func (s *AgentSuite) TestALongToolErrorIsCut() {
	back := s.failsWith(errors.New(strings.Repeat("the order service is down. ", 400)))

	logged, _ := back["error"].(string)
	s.True(strings.HasSuffix(logged, "… [truncated]"), logged)
	s.Less(len(logged), 8192)
}

// reportingTool answers its call with result and err after telling the agent report.
type reportingTool struct {
	report ToolReport
	result string
	err    error
}

func (r *reportingTool) Run(ctx context.Context, _ llm.ToolCall) ([]llm.ContentPart, error) {
	ReportTool(ctx, r.report)
	return llm.TextParts(r.result), r.err
}

// reportedBy has the caller ask for an order that runner carries out.
func (s *AgentSuite) reportedBy(runner ToolRunner) map[string]any {
	s.logs = &logLines{}
	s.ownsTools("")
	s.join(false)
	s.agent.options.ToolRunner = runner
	s.model.reply = []string{"Let me check."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "where is my order")

	return s.loggedOnce(toolBack)
}

// A connector call cut off at its binding's timeout answers the model with words and no error:
// only its runner's report says it failed.
func (s *AgentSuite) TestAConnectorCallItsRunnerReportsFailedIsLoggedAsFailed() {
	back := s.reportedBy(&reportingTool{report: ToolReport{Connector: "github", ErrorCode: "outcome_unknown"},
		result: "outcome_unknown: lookup_order did not answer in time."})

	s.Equal("ok", back["outcome"], "the agent got an answer for the model")
	s.Equal("github", back["connector"])
	s.Equal(false, back["success"])
	s.Equal("outcome_unknown", back["error_code"])
	s.NotContains(back, "error", "the runner said no words of the failure")
}

// A connector call the router answered itself, such as one whose tool was left out, was never
// sent. The line says it was refused and failed, and gives the reason the router reported.
func (s *AgentSuite) TestAConnectorCallTheRouterRefusedIsLoggedAsRefused() {
	back := s.reportedBy(&reportingTool{
		report: ToolReport{Connector: "github", ErrorCode: "denied", Error: "github's lookup_order cannot be used", Refused: true},
		result: `{"status":"unavailable_tool"}`,
	})

	s.Equal("refused", back["outcome"])
	s.Equal("github", back["connector"])
	s.Equal(false, back["success"])
	s.Equal("denied", back["error_code"])
	s.Equal("github's lookup_order cannot be used", back["error"])
}

func (s *AgentSuite) TestAConnectorCallThatAnsweredNamesItsConnector() {
	back := s.reportedBy(&reportingTool{report: ToolReport{Connector: "github"}, result: "order 12 ships tomorrow"})

	s.Equal(connectorLineKeys, slices.Sorted(maps.Keys(back)), "a call that asks nothing logs the keys main logs")
	s.NotContains(back, "approval")

	s.Equal("github", back["connector"])
	s.Equal(true, back["success"])
	s.Equal("", back["error_code"])
	s.NotContains(back, "error")
}

// The error a connector call returned can echo what its runner redacts, a path or a token, so
// the line has the runner's words and code in its place.
func (s *AgentSuite) TestAConnectorCallsErrorIsWhatItsRunnerReported() {
	back := s.reportedBy(&reportingTool{
		report: ToolReport{Connector: "github", ErrorCode: "customer_auth", Error: "the token was refused"},
		err:    errors.New("stub: POST /orders/12/refund was refused"),
	})

	s.Equal("error", back["outcome"])
	s.Equal(false, back["success"])
	s.Equal("customer_auth", back["error_code"])
	s.Equal("the token was refused", back["error"])
	s.NotContains(fmt.Sprint(back), "/orders/12/refund", "the returned error is not logged")
}

// A caller's own tool fails in words of its own, which can carry its users' data: the line
// says it failed and how, and leaves the words out.
func (s *AgentSuite) TestACallersToolFailureIsLoggedWithoutItsWords() {
	words := "no order for ana@example.com, call +1 555 010 0199"
	back := s.reportedBy(&reportingTool{report: ToolReport{Client: true}, err: errors.New(words)})

	s.Equal("error", back["outcome"])
	s.Equal(false, back["success"])
	s.Equal("error", back["error_code"])
	s.NotContains(back, "error")
	// Every 10-character window of the words is checked against every field, so a slice of them
	// cannot leak. A window is too long to match a clock-based id by chance. The logger masks a
	// phone number, so the windows inside it never reach the line.
	for key, value := range back {
		for from := 0; from+10 <= len(words); from++ {
			s.NotContainsf(fmt.Sprint(value), words[from:from+10], "the field %s carries the caller's words", key)
		}
	}
}

// interruptsATool has the caller interrupt while a tool runs, the tool asking policy of the
// agent, then lets the tool return.
func (s *AgentSuite) interruptsATool(policy ToolPolicy, runner ToolRunner, began <-chan struct{}) {
	s.ownsTools("")
	s.toolPolicy = func(string) ToolPolicy { return policy }
	s.join(true)
	s.agent.options.ToolRunner = runner
	s.model.reply = []string{"Let me check the order."}
	s.asksFor("lookup_order", `{"order":"12"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)
	s.says(participant, "where is my order")
	select {
	case <-began:
	case <-time.After(settleFor):
		s.FailNow("the tool did not start")
	}
	s.flow.then = []string{`{"disposition":"wait","floor":"stop"}`}
	s.replyWentOut()
	s.mutters(participant, "stop cancel that lookup")
}

func (s *AgentSuite) TestAToolAnsweredAsStillRunningIsLoggedSoWhenItComesBack() {
	s.logs = &logLines{}
	before, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "still-running")
	runner := &holdingTool{began: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(runner.release) })
	defer release()
	s.interruptsATool(ToolPolicy{Waits: true}, runner, runner.began)
	s.eventually(func() bool {
		return strings.Contains(fmt.Sprint(s.history()), stillRunning)
	}, "the interrupted call was not answered")

	release()

	s.Equal("still-running", s.loggedOnce(toolBack)["outcome"])
	after, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "still-running")
	s.Equal(before+1, after)
}

// cancelledTool runs until its call is cancelled.
type cancelledTool struct{ began chan struct{} }

func (r *cancelledTool) Run(ctx context.Context, _ llm.ToolCall) ([]llm.ContentPart, error) {
	close(r.began)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *AgentSuite) TestAToolCancelledByTheCallerIsLoggedAsCancelled() {
	s.logs = &logLines{}
	before, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "cancelled")
	runner := &cancelledTool{began: make(chan struct{})}
	s.interruptsATool(ToolPolicy{Cancels: true}, runner, runner.began)

	back := s.loggedOnce(toolBack)
	s.Equal("cancelled", back["outcome"])
	s.Equal(false, back["success"])
	s.Equal("cancelled", back["error_code"])
	after, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "cancelled")
	s.Equal(before+1, after)
}

func (s *AgentSuite) TestAnUtteranceIsLoggedWithWhatStartedItsTurn() {
	s.logs = &logLines{}
	s.waitsOnATool()

	s.eventually(func() bool { return len(s.logs.records(spokeSpeech)) == 2 }, "the utterances never finished")
	for _, kind := range []string{kindHold, kindTool} {
		spoke := byKind(s.logs.records(spokeSpeech), kind)
		s.Require().Len(spoke, 1, kind)
		s.Equal("INFO", spoke[0]["level"])
		s.Contains(spoke[0], "audio_ms")
		s.Equal(false, spoke[0]["synthesis_cut"])
		s.Equal(false, spoke[0]["turn_abandoned"])
	}
}

func (s *AgentSuite) TestAnUtteranceTakenIsLoggedWithWhatStartedItsTurn() {
	s.logs = &logLines{}
	s.join(true)
	s.agent.turns.started("turn-a", kindCaller)
	s.agent.turns.started("tool-b", kindTool)

	s.voiceSends(2, interleaved()...)

	took := s.logs.records(tookSpeech)
	s.Require().Len(took, 2)
	s.Equal("INFO", took[0]["level"])
	s.Equal([]any{"turn-a", kindCaller}, []any{took[0]["synthesis"], took[0]["kind"]})
	s.Equal([]any{"tool-b", kindTool}, []any{took[1]["synthesis"], took[1]["kind"]})
}

func (s *AgentSuite) TestAHoldLineIsLoggedWithoutItsWords() {
	s.logs = &logLines{}
	s.waitsOnATool()

	chose := s.loggedOnce(choseLine)
	s.Equal("INFO", chose["level"])
	s.Equal(kindHold, chose["kind"])
	s.NotContains(chose, "line", "what the agent says is the caller's conversation")
}

func (s *AgentSuite) TestTwoUtterancesPublishedAtOnceAreCountedOpenTogether() {
	s.join(true)
	samples, aboveOne := histogramOf("router_agent_open_utterances", "provider", "stub")

	s.voiceSends(2, interleaved()...)

	afterSamples, afterAboveOne := histogramOf("router_agent_open_utterances", "provider", "stub")
	s.Equal(uint64(4), afterSamples-samples, "one sample a published chunk")
	s.Equal(uint64(3), afterAboveOne-aboveOne, "every chunk after the second utterance began went out with two open")
}

func (s *AgentSuite) TestACallTheRouterRefusesItselfIsLoggedAsRefused() {
	// The model asks again for a call it made, so the router answers from the first and
	// never runs the tool.
	s.logs = &logLines{}
	refusedBefore, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "refused")
	s.ownsTools("order 12 ships tomorrow")
	s.join(false)
	s.model.reply = []string{}
	s.model.keepCalling = true
	s.asksFor("lookup_order", `{"order": "12"}`)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.says(participant, "where is order twelve")

	s.eventually(func() bool { return len(s.logs.records(toolBack)) >= 2 }, "the repeated call never came back")
	back := s.logs.records(toolBack)
	s.Equal("ok", back[0]["outcome"], "the first call ran the tool")
	s.Equal("refused", back[1]["outcome"])
	s.Len(s.runner.asked(), 1, "the refused call ran the tool")
	refusedAfter, _ := histogramOf("router_agent_tool_call_seconds", "outcome", "refused")
	s.Greater(refusedAfter, refusedBefore, "the refused calls were not counted as refused")
}

// originOfSpoken is what started the turn that said text.
func (s *AgentSuite) originOfSpoken(text string) origin {
	for _, request := range s.voice.spoken() {
		if strings.Contains(request.Text, text) {
			return s.agent.turns.originOf(turnOf(request.ID))
		}
	}
	s.FailNow("never said: " + text)
	return origin{}
}

func (s *AgentSuite) TestASpeculativeCallerTurnIsRecordedAsTheCallerAndParentsTheTurnsAfterIt() {
	s.logs = &logLines{}
	s.speculates = true
	s.waitsOnATool()

	s.eventually(func() bool { return len(s.logs.records(turnTiming)) == 2 }, "both turns were never measured")
	timings := s.logs.records(turnTiming)
	callers, tools := byKind(timings, kindCaller), byKind(timings, kindTool)
	s.Require().Len(callers, 1, "the speculative reply was not recorded as the caller's turn")
	s.Require().Len(tools, 1)
	s.Equal(s.callerTurn(), callers[0]["turn"])
	s.Equal(s.callerTurn(), tools[0]["parent"])
	hold := s.originOfSpoken("Pulling up order twelve now.")
	s.Equal(origin{kind: kindHold, parent: s.callerTurn(), pipeline: pipelineCascade}, hold)
}

func (s *AgentSuite) TestANativeCallerTurnIsRecordedAsTheCallerAndParentsTheTurnsAfterIt() {
	peer := s.joinNativeDelegating()
	s.nativeFrame(peer, "session.update")
	s.nativeSend(peer, `{"type":"input_audio_buffer.speech_stopped"}`)
	s.nativeSend(peer, `{"type":"response.created","response":{"id":"r1"}}`)

	s.Eventually(func() bool { return s.agent.turns.originOf("r1").kind == kindCaller }, time.Second, time.Millisecond)

	s.agent.turns.started("after", kindTool)
	s.Equal("r1", s.agent.turns.originOf("after").parent)
}

func (s *AgentSuite) TestAGreetingIsRecordedAsALineSaid() {
	s.join(true)

	s.Require().NoError(s.agent.Greet(s.ctx, "Northwind, how can I help?", false))

	s.eventually(func() bool { return s.spokenText("Northwind, how can I help?") }, "the greeting was never said")
	s.Equal(kindSay, s.originOfSpoken("Northwind, how can I help?").kind)
}

func (s *AgentSuite) TestAMurmurIsRecordedAsABackchannel() {
	s.duplex = DuplexOptions{Backchannel: true, BackchannelWords: 4}
	s.join(true)
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.mutters(participant, "so I was wondering whether")

	s.eventually(func() bool { return countOf[Backchannel](s.reported()) == 1 }, "the agent never murmured")
	murmur, _ := firstOf[Backchannel](s.reported())
	s.eventually(func() bool { return s.spokenText(murmur.Text) }, "the murmur never reached the voice")
	s.Equal(kindBackchannel, s.originOfSpoken(murmur.Text).kind)
}

func (s *AgentSuite) TestAnAnswerToDelegatedWorkIsRecordedAsAFollowUpToTheCallerTurn() {
	s.onFakeClock(func() {
		s.delegates()
		s.join(true)
		s.model.reply = []string{`Let me check. <ask skill="think">15% of 84.20</ask>`}
		s.model.then = []string{"That comes to 12.63."}
		s.subagent.reply = []string{"It is 12.63."}
		participant := stt.Participant{ID: "alice"}
		s.speak(participant)

		s.says(participant, "what is 15% of 84.20")

		s.eventually(func() bool { return s.spokenText("That comes to 12.63.") }, "the answer was never said")
		s.Equal(origin{kind: kindFollowUp, parent: s.callerTurn(), pipeline: pipelineCascade}, s.originOfSpoken("That comes to 12.63."))
	})
}

func (s *AgentSuite) TestTheIntroductionOfAWarmTransferIsRecordedAsAHandoffToTheCallerTurn() {
	s.onFakeClock(func() {
		s.onACall()
		s.join(false)
		s.agent.prompt = "Hand callers who want a person to +15550001111."
		s.model.reply = []string{"One moment."}
		s.asksFor("transfer", `{"to":"+15550001111","summary":"Alice needs a refund on order 12."}`)
		participant := stt.Participant{ID: "alice"}
		s.speak(participant)

		s.says(participant, "I want to speak to a person")
		s.eventually(func() bool { return len(s.line.handedOver()) == 1 }, "nobody was dialled")
		s.speak(stt.Participant{ID: "human"})

		s.eventually(func() bool { return s.spokenText("Alice needs a refund on order 12.") }, "the human was never introduced")
		s.Equal(origin{kind: kindHandoff, parent: s.callerTurn(), pipeline: pipelineCascade}, s.originOfSpoken("Alice needs a refund on order 12."))
	})
}

func (s *AgentSuite) TestAQuestionAskedIntoSilenceIsLoggedAsACheckIn() {
	s.logs = &logLines{}
	s.join(true)
	s.model.composes = []string{"Anything else on the booking?"}
	participant := stt.Participant{ID: "alice"}
	s.speak(participant)

	s.agent.checkIn(participant, idlePurpose)

	s.Equal(kindCheckIn, s.loggedOnce(choseLine)["kind"])
}

func (s *AgentSuite) TestALineForADelegatedTaskIsAnUpdateAndALineForASilenceACheckIn() {
	s.Equal(kindHold, composedKind(holdPurpose))
	s.Equal(kindUpdate, composedKind(updatePurpose))
	s.Equal(kindCheckIn, composedKind(idlePurpose))
}

func (s *AgentSuite) TestOnlyTheLatestTurnsKeepTheirOrigin() {
	tracker := newTurnTracker(routing.Owner{}, nil)
	for index := range originsKept + 1 {
		tracker.started(fmt.Sprintf("tool-%d", index), kindTool)
	}

	s.Equal(origin{}, tracker.originOf("tool-0"), "the oldest turn outlived the cap")
	s.Equal(kindTool, tracker.originOf("tool-1").kind)
	s.Equal(kindTool, tracker.originOf(fmt.Sprintf("tool-%d", originsKept)).kind)
	s.Len(tracker.origins, originsKept)
}
