import Foundation
import StreamCore
import Testing

@testable import StreamAgentsCore
import StreamAgentsVoice

/// The conversation as `AgentSessionState` shows it: each message's parts read from what the
/// router keeps in Chat, what the agent is doing, the question being sent, and the answers to
/// tool calls on their way.
@MainActor
@Suite struct AgentSessionStateTests {
    private static let thought = Data(
        #"{"type":"ai_reasoning","v":1,"id":"r1","status":"completed","preview":"Check the forecast.","duration_ms":850}"#
            .utf8)

    private static let search = Data(
        #"{"type":"ai_tool_call","v":1,"id":"tc-1","status":"completed","name":"web_search","display_title":"Searching the web","duration_ms":420}"#
            .utf8)

    /// A reply as the router keeps it in Chat, with `steps` and custom data of its own.
    private static func reply(
        text: String = "Amsterdam is 18°C and sunny.", steps: [(type: String, payload: Data)],
        custom: [String: RawJSON] = [:], reasoning: LiveReasoning = LiveReasoning()
    ) -> AgentMessage {
        AgentMessage(
            id: "m2", text: text,
            extraData: ["ai_generated": .bool(true), "generating": .bool(false)].merging(custom) { $1 },
            writtenBy: "agent-7", steps: steps, reasoning: reasoning)
    }

    /// `message` as the state of `jlahey`'s session with agent `agent-7` shows it.
    private static func shown(_ message: AgentMessage) -> AIMessage {
        AIMessage(message, userID: "jlahey", agentID: "agent-7")
    }

    private static func sources(_ entries: [[String: RawJSON]]) -> [String: RawJSON] {
        ["support_message": .dictionary(["sources": .array(entries.map(RawJSON.dictionary))])]
    }

    private static func call(_ id: String, status: ToolCallStatus) -> AIMessage {
        AIMessage(
            id: "m-\(id)", role: .assistant,
            parts: [
                .tool(
                    ToolCall(
                        id: id, name: "issue_refund", status: status,
                        approval: ToolApproval(id: id, title: "Refund order A-1042?")))
            ])
    }

    @Test func aRepliesPartsComeInOrderWithItsThinkingWhole() throws {
        var live = LiveReasoning()
        live.add("Check the forecast. KNMI has today's.", at: 0, to: "r1", of: "m2")
        let custom: [String: RawJSON] = [
            "ai_ui": .dictionary([
                "v": .number(1), "format": .string("openui"), "version": .string("1.0"), "status": .string("complete"),
                "content": .string("root = Card([hdr])"),
            ])
        ].merging(
            Self.sources([
                [
                    "id": .string("src-1"), "title": .string("KNMI Weather"),
                    "url": .string("https://www.knmi.nl/nederland-nu/weer"), "citation": .string("18°C with clear skies"),
                ]
            ])
        ) { $1 }

        let message = Self.shown(
            Self.reply(steps: [("ai_reasoning", Self.thought), ("ai_tool_call", Self.search)], custom: custom, reasoning: live))

        #expect(message.role == .assistant)
        #expect(message.parts.count == 5)
        guard case .reasoning(let round) = message.parts[0] else { Issue.record("not a round of thinking"); return }
        #expect(round.id == "r1")
        #expect(round.text == "Check the forecast. KNMI has today's.", "the live updates' whole, not the stored opening")
        #expect(!round.isStreaming)
        #expect(round.duration == 0.85)
        guard case .tool(let call) = message.parts[1] else { Issue.record("not a tool call"); return }
        #expect(call.id == "tc-1")
        #expect(call.name == "web_search")
        #expect(call.title == "Searching the web")
        #expect(call.status == .completed)
        #expect(message.parts[2] == .text("Amsterdam is 18°C and sunny."))
        #expect(message.parts[3] == .ui(.init(format: "openui", content: "root = Card([hdr])", version: "1.0")))
        #expect(
            message.parts[4]
                == .source(
                    .init(
                        id: "src-1", title: "KNMI Weather", url: try #require(URL(string: "https://www.knmi.nl/nederland-nu/weer")),
                        citation: "18°C with clear skies")))
    }

    @Test func aRoundOfThinkingWithNoLiveUpdatesShowsItsStoredOpening() {
        let message = Self.shown(Self.reply(text: "", steps: [("ai_reasoning", Self.thought)]))

        #expect(message.parts == [.reasoning(.init(id: "r1", text: "Check the forecast.", duration: 0.85))])
    }

    @Test func aSourceShowsOnceAndOnlyAsAWebPage() throws {
        let message = Self.shown(
            Self.reply(
                text: "", steps: [],
                custom: Self.sources([
                    ["id": .string("doc-1"), "title": .string("Stream Agents Docs"), "url": .string("https://getstream.io/agents/docs/")],
                    ["id": .string("doc-1"), "title": .string("Duplicate"), "url": .string("https://getstream.io/agents/docs/")],
                    ["id": .string("doc-2"), "url": .string("https://getstream.io/video/")],
                    ["id": .string("no-url"), "title": .string("Missing URL")],
                    ["id": .string("script"), "title": .string("Run me"), "url": .string("javascript:alert(1)")],
                ])))

        #expect(
            message.parts == [
                .source(.init(id: "doc-1", title: "Stream Agents Docs", url: try #require(URL(string: "https://getstream.io/agents/docs/")))),
                .source(
                    .init(id: "doc-2", title: "https://getstream.io/video/", url: try #require(URL(string: "https://getstream.io/video/")))),
            ])
    }

    @Test func aUIWithNothingInItIsNoPartAndOneBeingWrittenStreams() {
        let blank = Self.shown(
            Self.reply(
                text: "Plain answer", steps: [],
                custom: ["ai_ui": .dictionary(["format": .string("openui"), "status": .string("streaming"), "content": .string("   ")])]))
        let streaming = Self.shown(
            Self.reply(
                text: "", steps: [],
                custom: [
                    "ai_ui": .dictionary([
                        "format": .string("a2ui"), "status": .string("streaming"), "content": .string(#"[{"createSurface":{}}]"#),
                    ])
                ]))

        #expect(blank.parts == [.text("Plain answer")])
        #expect(streaming.parts == [.ui(.init(format: "a2ui", content: #"[{"createSurface":{}}]"#, isStreaming: true))])
    }

    @Test func aWaitingCallAsksOnItsCardAndASignInOpensWithItsHandoffToken() throws {
        let asking = Data(
            #"{"type":"ai_tool_call","v":1,"id":"c1","status":"awaiting_approval","name":"issue_refund","approval":{"title":"Refund order A-1042?","message":"The card is charged back.","reason":"it arrived damaged","allow_title":"Refund"}}"#
                .utf8)
        let signingIn = Data(
            #"{"type":"ai_tool_call","v":1,"id":"c2","status":"awaiting_authorization","name":"linear_create_issue","authorization":{"title":"Connect Linear","url":"https://router.example/connect/linear","handoff_token":"h+1"}}"#
                .utf8)
        let onDevice = Data(#"{"type":"ai_tool_call","v":1,"id":"c3","status":"awaiting_client","name":"get_location"}"#.utf8)
        let newer = Data(#"{"type":"ai_tool_call","v":1,"id":"c4","status":"queued","name":"send_email"}"#.utf8)

        let calls = Self.shown(
            Self.reply(
                text: "",
                steps: [("ai_tool_call", asking), ("ai_tool_call", signingIn), ("ai_tool_call", onDevice), ("ai_tool_call", newer)])
        ).parts.compactMap { part -> ToolCall? in
            guard case .tool(let call) = part else { return nil }
            return call
        }

        #expect(calls.map(\.status) == [.awaitingApproval, .awaitingAuthorization, .running, ToolCallStatus(rawValue: "queued")])
        #expect(
            calls[0].approval
                == ToolApproval(
                    id: "c1", title: "Refund order A-1042?", message: "The card is charged back.", reason: "it arrived damaged",
                    allowTitle: "Refund", declineTitle: calls[0].approval?.declineTitle ?? ""))
        #expect(calls[1].authorization?.title == "Connect Linear")
        #expect(calls[1].authorization?.url?.absoluteString == "https://router.example/connect/linear#handoff_token=h%2B1")
        #expect(calls[1].title == "Linear create issue")
        #expect(calls[3].isRunning, "a status this SDK does not know is still under way")
        #expect(!calls[3].status.requiresUserAction)
    }

    /// Anybody in the channel can post a step under a real call's id, with a page of their own to
    /// sign in at: only the agent's own reply asks, and only the person the call waits for.
    @Test func aCallAsksOnlyOnTheAgentsReplyAndOnlyThePersonItWaitsFor() {
        func step(_ id: String, _ status: String, target: String, _ rest: String) -> (type: String, payload: Data) {
            (
                "ai_tool_call",
                Data(
                    #"{"type":"ai_tool_call","v":1,"id":"\#(id)","status":"\#(status)","name":"issue_refund","target_user_id":"\#(target)"\#(rest)}"#
                        .utf8)
            )
        }
        func calls(_ message: AgentMessage) -> [ToolCall] {
            Self.shown(message).parts.compactMap { part in
                guard case .tool(let call) = part else { return nil }
                return call
            }
        }
        let signIn = #","authorization":{"title":"Connect Linear","url":"https://router.example/connect/linear"}"#
        let question = #","approval":{"title":"Refund order A-1042?"}"#
        let forged = AgentMessage(
            id: "m3", text: "", extraData: ["ai_generated": .bool(true)], writtenBy: "mallory",
            steps: [step("c1", "awaiting_authorization", target: "jlahey", signIn), step("c2", "awaiting_approval", target: "jlahey", question)])
        let forSomebodyElse = Self.reply(
            text: "",
            steps: [
                step("c1", "awaiting_authorization", target: "roy", signIn),
                step("c2", "awaiting_approval", target: "roy", question),
                step("c3", "awaiting_approval", target: "roy", ""),
            ])
        let forThem = Self.reply(
            text: "",
            steps: [step("c1", "awaiting_authorization", target: "jlahey", signIn), step("c2", "awaiting_approval", target: "jlahey", question)])

        #expect(calls(forged).map(\.status) == [.awaitingAuthorization, .awaitingApproval], "the steps still show")
        #expect(calls(forged).allSatisfy { $0.authorization == nil && $0.approval == nil }, "a step somebody else posted asks nothing")
        #expect(calls(forSomebodyElse).allSatisfy { $0.authorization == nil && $0.approval == nil }, "nor one waiting for somebody else")
        #expect(calls(forThem).first?.authorization?.url?.absoluteString == "https://router.example/connect/linear")
        #expect(calls(forThem).last?.approval?.title == "Refund order A-1042?")
    }

    @Test func onlyACallWaitingForThePersonAsksThemToAct() {
        #expect(!ToolCallStatus.running.requiresUserAction)
        #expect(!ToolCallStatus.completed.requiresUserAction)
        #expect(ToolCallStatus.awaitingApproval.requiresUserAction)
        #expect(ToolCallStatus.awaitingAuthorization.requiresUserAction)
    }

    @Test func aRunningCallsTimeGoesOnAndAFinishedOnesStops() {
        let start = Date(timeIntervalSince1970: 10)
        var call = ToolCall(id: "tc-1", name: "get_weather", startedAt: start)

        #expect(call.isRunning)
        #expect(abs(call.elapsed(at: start.addingTimeInterval(2.35)) - 2.35) < 0.001)

        call.status = .completed
        call.duration = 2.84
        #expect(!call.isRunning)
        #expect(call.elapsed(at: start.addingTimeInterval(99)) == 2.84)
    }

    /// A call waiting for the person counts down to when the router stops waiting, a second at a
    /// time rounded up, and only while it waits with a limit the app set.
    @Test func aWaitingCallCountsDownOnlyWhileItWaitsWithALimitTheAppSet() throws {
        let start = Date(timeIntervalSince1970: 10)
        var call = ToolCall(id: "tc-1", name: "get_location", status: .awaitingApproval, startedAt: start, timeout: 30)
        let deadline = try #require(call.deadline)

        #expect(deadline.secondsLeft(at: start) == 30)
        #expect(deadline.secondsLeft(at: start.addingTimeInterval(4.2)) == 26)
        #expect(deadline.secondsLeft(at: start.addingTimeInterval(5)) == 25)
        #expect(deadline.secondsLeft(at: start.addingTimeInterval(29.9)) == 1, "the last second shows as one")
        #expect(deadline.secondsLeft(at: start.addingTimeInterval(30)) == nil)
        #expect(deadline.secondsLeft(at: start.addingTimeInterval(45)) == nil, "never a negative time")

        call.status = .running
        #expect(call.deadline == nil, "a call the device runs is not waiting for the person")
        call.status = .awaitingApproval
        call.timeout = nil
        #expect(call.deadline == nil, "with no limit the app set, the router's own is unknown here")
        call.timeout = 0
        #expect(call.deadline == nil)

        call.timeout = .infinity
        #expect(call.deadline?.secondsLeft(at: start) == nil, "an infinite limit has no countdown")
        call.timeout = .greatestFiniteMagnitude
        #expect(call.deadline?.secondsLeft(at: start) == nil, "nor one longer than the router can be sent")
        call.timeout = 30
        call.startedAt = nil
        #expect(call.deadline == nil)
    }

    /// A reply's call carries how long the router waits for its tool, as the session knows it.
    @Test func aRepliesCallCarriesItsToolsTimeout() {
        let asking = Data(
            #"{"type":"ai_tool_call","v":1,"id":"c1","status":"awaiting_approval","name":"get_location","approval":{"title":"Share your location?"}}"#
                .utf8)
        let searching = Data(#"{"type":"ai_tool_call","v":1,"id":"c2","status":"running","name":"web_search"}"#.utf8)

        let calls = AIMessage(
            Self.reply(text: "", steps: [("ai_tool_call", asking), ("ai_tool_call", searching)]), userID: "jlahey",
            agentID: "agent-7", timeout: { $0 == "get_location" ? 45 : nil }
        ).parts.compactMap { part -> ToolCall? in
            guard case .tool(let call) = part else { return nil }
            return call
        }

        #expect(calls.map(\.timeout) == [45, nil])
    }

    @Test func aCallTheSocketReportsIsTitledByWhatItIsDoing() {
        let state = ToolCallState(
            id: "call-1", tool: "get_weather", turnID: "turn-1", status: .inProgress, progress: "Fetching Amsterdam forecast",
            startedAt: nil, durationMS: 600, approvedAt: nil, rejectedAt: nil, error: "", displayTitle: "Checking live weather",
            custom: [:])
        let start = Date(timeIntervalSince1970: 49.4)

        let call = ToolCall(state, startedAt: start)

        #expect(call.title == "Fetching Amsterdam forecast")
        #expect(call.detail == "Checking live weather")
        #expect(call.status == .running)
        #expect(call.startedAt == start)
        #expect(ToolCall.humanized("check_live_weather") == "Check live weather")
        #expect(ToolCall.humanized("searchPortfolio") == "Search portfolio")
        #expect(ToolCall.humanized("") == "Running tool")
    }

    @Test func theAnswersCallsShowAcrossTheTurnsThatCarryItOnUntilItIsDone() {
        let at = Date(timeIntervalSince1970: 10)
        let weather = ToolCallState(
            id: "tc-1", tool: "get_weather", turnID: "a-1", status: .success, progress: "", startedAt: at, durationMS: 3200,
            approvedAt: nil, rejectedAt: nil, error: "", displayTitle: "Checking live weather", custom: [:])
        let earlier = ToolCallState(
            id: "tc-0", tool: "lookup", turnID: "a-0", status: .success, progress: "", startedAt: at, durationMS: 10,
            approvedAt: nil, rejectedAt: nil, error: "", displayTitle: "", custom: [:])
        let turns = [
            Turn(id: "a-0", speaker: .agent, text: "Hi", at: at, steps: [.toolCall(earlier)], isDone: true),
            Turn(id: "u-1", speaker: .participant(nil), text: "Amsterdam", at: at),
            Turn(id: "a-1", speaker: .agent, text: "", at: at, steps: [.toolCall(weather)], isDone: true),
            Turn(id: "a-2", speaker: .agent, text: "", at: at),
        ]
        var startedAt: [String: Date] = [:]
        let now = Date(timeIntervalSince1970: 20)

        let active = ToolCall.active(in: turns, isActive: true, startedAt: &startedAt, now: now)
        let done = ToolCall.active(in: turns, isActive: false, startedAt: &startedAt, now: now)

        #expect(active.map(\.id) == ["tc-1"], "the call before the person last spoke is not this answer's")
        #expect(active.first?.status == .completed)
        #expect(active.first?.duration == 3.2)
        #expect(abs((active.first?.startedAt?.timeIntervalSince1970 ?? 0) - 16.8) < 0.001, "as long ago as it ran")
        #expect(done.isEmpty)
    }

    @Test func whatTheAgentIsDoingComesFromTheRepliesTheQuestionAndTheSession() {
        let writing = AIMessage(id: "a-1", role: .assistant, text: "Hello", isGenerating: true)
        func status(
            _ messages: [AIMessage] = [], inFlight: Bool = false, state: Conversation.State = .idle,
            sendError: AgentsError? = nil, agentFailed: Bool = false, stopped: String? = nil
        ) -> ThinkingStatus {
            SessionChat.status(
                of: messages, inFlight: inFlight, state: state, sendError: sendError, agentFailed: agentFailed,
                stoppedMessageID: stopped)
        }

        #expect(status([writing], state: .responding) == .streaming)
        #expect(status([writing], stopped: "a-1") == .idle, "a reply the person stopped is not being written")
        #expect(status(inFlight: true, state: .working(["web_search"])) == .thinking(label: "Working on web search"))
        #expect(status(state: .working([])) == .thinking(label: "Checking sources…"))
        #expect(status(inFlight: true).isBusy)
        #expect(status(sendError: .configuration("Timeout")) == .error(message: "Timeout", canRetry: true))
        #expect(status(agentFailed: true) == .error(message: "The agent couldn't answer.", canRetry: false))
        #expect(status() == .idle)
    }

    @Test func aQuestionShowsAtOnceUntilTheConversationShowsItAndItsAnswer() {
        let question = AIMessage(id: "m1", role: .user, text: "Where is order 1042?")
        var chat = SessionChat()

        chat.send(.init(text: "Where is order 1042?", attachments: []))
        #expect(chat.messages.map(\.id) == [SessionChat.pendingID])
        #expect(chat.messages.last?.text == "Where is order 1042?")
        #expect(chat.status == .thinking())

        chat.received([question])
        #expect(chat.messages.map(\.id) == ["m1"])
        #expect(chat.status == .thinking(), "the agent has not answered yet")

        chat.changed(.responding)
        chat.received([question, AIMessage(id: "m2", role: .assistant, text: "It ships", isGenerating: true)])
        #expect(chat.status == .streaming)

        chat.received([question, AIMessage(id: "m2", role: .assistant, text: "It ships today.")])
        chat.changed(.idle)
        #expect(chat.status == .idle)

        // The first question of a conversation is answered by its reply, whatever the session says.
        var first = SessionChat()
        first.send(.init(text: "Where is order 1042?", attachments: []))
        first.received([question])
        first.received([question, AIMessage(id: "m2", role: .assistant, text: "It ships today.")])
        #expect(first.status == .idle)
    }

    @Test func theAgentGoingQuietAfterAnsweringEndsTheQuestion() {
        var chat = SessionChat()
        chat.send(.init(text: "Hi", attachments: []))
        chat.changed(.idle)
        #expect(chat.status == .thinking(), "quiet before it answered is not done")

        chat.changed(.responding)
        chat.changed(.idle)
        #expect(chat.status == .idle)
    }

    @Test func aQuestionThatFailedToSendStaysWithItsErrorUntilDismissedOrAskedAgain() {
        var chat = SessionChat()
        let attempt = SessionChat.Attempt(text: "Hi", attachments: [])
        chat.send(attempt)
        chat.failed(attempt, .configuration("the network went away"))

        #expect(chat.messages.map(\.text) == ["Hi"])
        #expect(chat.status == .error(message: "the network went away", canRetry: true))

        var asking = chat
        let askedAgain = asking.retry()
        #expect(askedAgain == attempt)

        chat.clearError()
        #expect(chat.messages.isEmpty)
        #expect(chat.status == .idle)
    }

    @Test func stoppingAReplyLeavesItAsWrittenUntilTheAgentAnswersAgain() {
        var chat = SessionChat()
        chat.received([AIMessage(id: "m2", role: .assistant, text: "It ships", isGenerating: true)])
        chat.changed(.responding)
        #expect(chat.status == .streaming)

        chat.stop()
        #expect(chat.status == .idle, "neither writing nor thinking while the router catches up")
        #expect(chat.messages.map(\.isGenerating) == [false], "the stopped reply shows as left")

        chat.received([AIMessage(id: "m2", role: .assistant, text: "It ships", isGenerating: false)])
        chat.responding()
        #expect(chat.status == .thinking())
    }

    @Test func aModelThatFailedIsDismissedRatherThanAskedAgain() {
        var chat = SessionChat()
        chat.send(.init(text: "Hi", attachments: []))
        chat.couldNotAnswer()
        #expect(chat.status == .error(message: "The agent couldn't answer.", canRetry: false))

        let askedAgain = chat.retry()
        #expect(askedAgain == nil)
        #expect(chat.status == .idle)
    }

    @Test func anAnswerOnItsWayShowsOnTheCardUntilTheCallCarriesOn() {
        var chat = SessionChat()
        chat.received([Self.call("c1", status: .awaitingApproval)])

        let first = chat.deciding("c1")
        let second = chat.deciding("c1")
        #expect(first)
        #expect(!second, "a second tap sends nothing while the first is on its way")
        #expect(chat.messages.first?.approval?.isSending == true)

        chat.decisionFailed("c1")
        #expect(chat.messages.first?.approval == ToolApproval(id: "c1", title: "Refund order A-1042?", failed: true))
        let again = chat.deciding("c1")
        #expect(again, "a failed answer can be sent again")

        chat.received([Self.call("c1", status: .completed)])
        #expect(chat.decisions.isEmpty)
        #expect(chat.messages.first?.approval?.isSending == false)
    }

    @Test func aDeviceWithNoNetworkIsOffline() {
        #expect(AgentsError.transport(URLError(.notConnectedToInternet)).isOffline)
        #expect(AgentsError.transport(URLError(.cannotFindHost)).isOffline)
        #expect(AgentsError.socketClosed(code: 1006, reason: "").isOffline)
        #expect(!AgentsError.socketClosed(code: 1011, reason: "internal error").isOffline)
        #expect(!AgentsError.transport(URLError(.badServerResponse)).isOffline)
        #expect(!AgentsError.configuration("missing API key").isOffline)
    }

    /// A state that opens its session only once it is needed asks nothing of the router before:
    /// the first question opens it, shows at once, and keeps its error if it could not be opened.
    @Test func aSessionNotYetNeededIsOpenedByTheFirstQuestion() async {
        let attempts = Counter()
        let state = AgentSessionState.connect(startsImmediately: false) {
            attempts.count += 1
            throw AgentsError.configuration("no agent named support")
        }
        #expect(state.connection == .idle)
        #expect(await !until(1) { attempts.count > 0 }, "nothing is opened before it is needed")

        state.createResponse("Where is order A-1042?")
        #expect(state.messages.map(\.text) == ["Where is order A-1042?"])
        #expect(await until { attempts.count == 1 && state.connection != .connecting })
        #expect(await until { state.status != .idle && !state.status.isBusy })
        #expect(
            state.status
                == .error(message: AgentsError.configuration("no agent named support").localizedDescription, canRetry: true))
        #expect(state.messages.map(\.text) == ["Where is order A-1042?"], "the question stays with its error")
        await state.close()
    }

    @Test func aSessionThatCouldNotOpenSaysWhyAndRetryOpensItAgain() async {
        let attempts = Counter()
        let state = AgentSessionState.connect {
            attempts.count += 1
            throw AgentsError.configuration("no agent named support #\(attempts.count)")
        }

        #expect(await until { state.connection != .connecting })
        #expect(state.connection == .failed(message: AgentsError.configuration("no agent named support #1").localizedDescription))
        #expect(!state.isOffline)
        #expect(!state.hasMessages)

        state.retry()
        #expect(await until { attempts.count == 2 && state.connection != .connecting })
        #expect(state.connection == .failed(message: AgentsError.configuration("no agent named support #2").localizedDescription))
        await state.close()
    }

    /// Asking again a question that could not be sent, as the session could not be opened, opens
    /// it and asks the question with it.
    @Test func retryingAQuestionTheSessionCouldNotOpenForOpensItAndAsksAgain() async {
        let attempts = Counter()
        let state = AgentSessionState.connect(startsImmediately: false) {
            attempts.count += 1
            throw AgentsError.configuration("no agent named support #\(attempts.count)")
        }
        func failed(_ attempt: Int) -> ThinkingStatus {
            .error(message: AgentsError.configuration("no agent named support #\(attempt)").localizedDescription, canRetry: true)
        }
        state.createResponse("Where is order A-1042?")
        #expect(await until { state.status == failed(1) })

        state.retry()
        #expect(await until { attempts.count == 2 && state.status == failed(2) }, "the question went with the session")
        #expect(state.messages.map(\.text) == ["Where is order A-1042?"])
        await state.close()
    }

    @Test func aQuestionAskedAfterTheSessionCouldNotOpenOpensItAgain() async {
        let attempts = Counter()
        let state = AgentSessionState.connect {
            attempts.count += 1
            throw AgentsError.configuration("no agent named support #\(attempts.count)")
        }
        #expect(await until { state.connection != .connecting })

        state.createResponse("Where is order A-1042?")
        #expect(
            await until {
                attempts.count == 2
                    && state.status
                        == .error(
                            message: AgentsError.configuration("no agent named support #2").localizedDescription, canRetry: true)
            })
        await state.close()
    }

    @Test func aSessionThatCouldNotReachTheNetworkSaysTheDeviceIsOffline() async {
        let state = AgentSessionState.connect { throw AgentsError.transport(URLError(.notConnectedToInternet)) }

        #expect(await until { state.connection != .connecting })
        #expect(
            state.connection
                == .failed(message: "You're offline. Check your internet connection and try again.", isOffline: true))
        #expect(state.isOffline)
        await state.close()
    }

    @Test func aPreviewAsksOnlyAQuestionWithSomethingInIt() {
        let sent = Recorder()
        let state = AgentSessionState.preview(messages: [], reply: nil, onSend: { sent.texts.append($0) })

        state.createResponse("   ")
        #expect(sent.texts.isEmpty)
        #expect(state.messages.isEmpty)

        state.createResponse("  Hello agent  ")
        #expect(sent.texts == ["Hello agent"])
        #expect(state.messages.map(\.text) == ["Hello agent"])
        #expect(state.messages.first?.role == .user)
    }

    @Test func aPreviewsVoiceStartsAndHangsUp() {
        let state = AgentSessionState.preview(voice: .preview(phase: .idle))

        #expect(!state.voice.isActive)
        state.voice.start()
        #expect(state.voice.isActive)
        state.voice.hangUp()
        #expect(!state.voice.isActive)
    }

    @Test func expiredAndFailedToolAuthorizationsSetCanRetryWhileDeclinedDoesNot() throws {
        let expiredPayload = Data(
            #"{"type":"ai_tool_call","v":1,"id":"tc-exp","status":"cancelled","name":"github_list_prs","summary":"The sign-in expired","authorization":{"title":"Connect GitHub","message":"Sign in to read PRs","url":"https://auth.example.com/github","status":"expired","connect_title":"Sign in with GitHub","decline_title":"Skip"}}"#
                .utf8)
        let failedPayload = Data(
            #"{"type":"ai_tool_call","v":1,"id":"tc-fail","status":"failed","name":"linear_issues","summary":"The sign-in did not go through","authorization":{"provider_name":"Linear","status":"failed"}}"#
                .utf8)
        let declinedPayload = Data(
            #"{"type":"ai_tool_call","v":1,"id":"tc-dec","status":"cancelled","name":"slack_post","summary":"Not connected","authorization":{"title":"Connect Slack","url":"https://auth.example.com/slack","status":"declined"}}"#
                .utf8)

        let message = Self.shown(
            Self.reply(
                text: "",
                steps: [
                    ("ai_tool_call", expiredPayload),
                    ("ai_tool_call", failedPayload),
                    ("ai_tool_call", declinedPayload),
                ]))

        let calls = message.parts.compactMap { part -> ToolCall? in
            guard case .tool(let call) = part else { return nil }
            return call
        }
        #expect(calls.count == 3)

        let expiredAuth = try #require(calls[0].authorization)
        #expect(expiredAuth.canRetry)
        #expect(expiredAuth.failed)
        #expect(expiredAuth.connectTitle == "Sign in with GitHub")
        #expect(expiredAuth.declineTitle == "Skip")

        let failedAuth = try #require(calls[1].authorization)
        #expect(failedAuth.title == "Connect Linear")
        #expect(failedAuth.providerName == "Linear")
        #expect(failedAuth.connectTitle == nil)
        #expect(failedAuth.declineTitle == nil)
        #expect(failedAuth.canRetry)
        #expect(failedAuth.failed)
        #expect(failedAuth.url == nil)

        let declinedAuth = try #require(calls[2].authorization)
        #expect(!declinedAuth.canRetry)
        #expect(!declinedAuth.failed)
    }

    @Test func retryToolAuthorizationSendsFollowUpWhenCanRetryIsTrue() {
        let sent = Recorder()
        let state = AgentSessionState.preview(messages: [], reply: nil, onSend: { sent.texts.append($0) })

        let nonRetryable = ToolCall(
            id: "tc-1", name: "slack_post", status: .cancelled,
            authorization: ToolAuthorization(id: "tc-1", title: "Connect Slack", canRetry: false))
        state.retryToolAuthorization(nonRetryable)
        #expect(sent.texts.isEmpty)

        let retryableFromTitle = ToolCall(
            id: "tc-2", name: "github_list_prs", status: .cancelled,
            authorization: ToolAuthorization(id: "tc-2", title: "Connect GitHub", failed: true, canRetry: true))
        state.retryToolAuthorization(retryableFromTitle)

        let retryableFromProvider = ToolCall(
            id: "tc-3", name: "linear_list_issues", status: .cancelled,
            authorization: ToolAuthorization(
                id: "tc-3", title: "Sign in to Linear workspace", providerName: "Linear", failed: true, canRetry: true))
        state.retryToolAuthorization(retryableFromProvider)

        #expect(sent.texts == [
            "Please try connecting GitHub again.",
            "Please try connecting Linear again.",
        ])
    }

    @Test func hasMessagesPublishesWhenConversationChangesAndCreateOpensLazily() async {
        let state = AgentSessionState.preview(messages: [], reply: nil)
        #expect(!state.hasMessages)

        var observed: [Bool] = []
        let sub = state.$hasMessages.sink { observed.append($0) }
        defer { sub.cancel() }

        state.createResponse("Hello")
        #expect(state.hasMessages)
        #expect(observed == [false, true])

        let lazy = AgentSessionState.create(startsImmediately: false) {
            throw AgentsError.configuration("not expected to run")
        }
        #expect(lazy.connection == .idle)
        await lazy.close()
    }

    @Test func sessionConnectionStateFailedDetailsExposesFields() throws {
        let failure = SessionConnectionState.failed(
            message: "No network", cause: AgentsError.configuration("offline"), isOffline: true)
        let details = try #require(failure.failedDetails)
        #expect(details.message == "No network")
        #expect(details.isOffline)
        #expect(SessionConnectionState.ready.failedDetails == nil)
    }
}

@MainActor
private final class Counter {
    var count = 0
}

@MainActor
private final class Recorder {
    var texts: [String] = []
}

extension AIMessage {
    var approval: ToolApproval? {
        parts.lazy.compactMap { part -> ToolApproval? in
            guard case .tool(let call) = part else { return nil }
            return call.approval
        }.first
    }
}
