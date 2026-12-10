import Foundation
import Testing

@testable import StreamAgentsCore
@testable import StreamAgentsVoice

/// A call as `VoiceState` shows it: its phase from the audio and the conversation, settled so it
/// does not flicker, and a caption revealed at the pace of the agent's voice.
@MainActor
@Suite struct VoiceStateTests {
    private static let at = Date(timeIntervalSince1970: 1)

    @Test func thePhaseIsWhoIsHeardAndThenWhatTheAgentIsDoing() {
        func target(
            agent: Bool = false, person: Bool = false, state: Conversation.State = .idle, userLast: Bool = false,
            awaiting: Bool = false
        ) -> CallConnectionState {
            VoicePhases.target(
                agentIsAudible: agent, personSpeaking: person, state: state, latestTurnIsUser: userLast,
                awaitingVoiceForReply: awaiting)
        }

        #expect(target(agent: true, state: .responding) == .speaking, "a reply is written before it is spoken")
        #expect(target(person: true) == .listening)
        #expect(target(state: .listening) == .listening)
        #expect(target(state: .working(["web_search", "calendar"])) == .working(["web_search", "calendar"]))
        #expect(target(state: .responding) == .thinking)
        #expect(target(userLast: true) == .thinking)
        #expect(target(awaiting: true) == .thinking, "a reply written and not heard yet")
        #expect(target() == .ready)
    }

    @Test func aPhaseIsSaidInWords() {
        #expect(CallConnectionState.speaking.statusLabel == "Speaking")
        #expect(CallConnectionState.listening.statusLabel == "Listening")
        #expect(CallConnectionState.working(["web_search", "calendar"]).statusLabel == "Working on web search and calendar")
        #expect(CallConnectionState.working([]).statusLabel == "Working")
        #expect(CallConnectionState.idle.statusLabel.isEmpty)
        #expect(!CallConnectionState.failed.isActive)
        #expect(CallConnectionState.connecting.isActive)
    }

    @Test func aPhaseShowsOnceItHeldAndNothingHappeningHoldsLonger() {
        let reply = Turn(id: "a-1", speaker: .agent, text: "It ships today.", at: Self.at)
        var phases = VoicePhases(now: 0)
        func update(agent: Bool, at now: TimeInterval) -> CallConnectionState {
            phases.update(agentIsAudible: agent, personSpeaking: false, state: .idle, turn: reply, now: now)
        }

        #expect(update(agent: true, at: 0.1) == .ready, "too soon after the last change")
        #expect(update(agent: true, at: 0.45) == .speaking)
        #expect(update(agent: false, at: 0.5) == .speaking, "a pause between words")
        #expect(update(agent: false, at: 1.0) == .speaking)
        #expect(update(agent: false, at: 1.31) == .ready)
    }

    @Test func aReplyIsCaptionedAtThePaceOfItsVoiceAndFadesAfter() {
        let reply = Turn(id: "a-1", speaker: .agent, text: "Hello there my friend", at: Self.at)
        var captions = VoiceCaptionTracker()

        let early = captions.update(turn: reply, agentIsAudible: true, agentIsAnswering: false, now: 0.5, elapsed: 0.5)
        #expect(early == VoiceCaption(text: "Hello", isUser: false), "seven characters said, whole words only")

        let over = captions.update(turn: reply, agentIsAudible: false, agentIsAnswering: false, now: 2.1, elapsed: 1.6)
        #expect(over?.text == "Hello there my friend", "the rest shows once the agent stopped for good")
        #expect(over?.isVisible == true)

        let later = captions.update(turn: reply, agentIsAudible: false, agentIsAnswering: false, now: 4.7, elapsed: 2.6)
        #expect(later?.isVisible == false)
    }

    @Test func whatThePersonSaidIsCaptionedWhole() {
        var captions = VoiceCaptionTracker()
        let heard = Turn(id: "u-1", speaker: .participant(nil), text: "Where is my order?", at: Self.at)

        #expect(
            captions.update(turn: heard, agentIsAudible: false, agentIsAnswering: false, now: 1, elapsed: 0)
                == VoiceCaption(text: "Where is my order?", isUser: true))
    }

    @Test func aCaptionHoldsBackAWordUntilAllOfItIsSaid() {
        #expect(VoiceCaptionTracker.said("Hello world", 8) == "Hello")
        #expect(VoiceCaptionTracker.said("Hello world", 11) == "Hello world")
        #expect(VoiceCaptionTracker.said("Hello", 3) == "")
    }

    @Test func whatWasWrittenBeforeTheCallIsNotItsLiveTurn() {
        let written = Turn(id: "chat-1", speaker: .agent, text: "Previous text reply", at: Self.at)
        let spoken = Turn(id: "voice-1", speaker: .participant(nil), text: "Hello", at: Self.at)

        #expect(VoicePhases.liveTurn(in: [written], excluding: ["chat-1"]) == nil)
        #expect(VoicePhases.liveTurn(in: [written, spoken], excluding: ["chat-1"]) == spoken)
    }

    @Test func whatFailedOnTheAgentsSideIsSaidByThePartThatFailed() {
        #expect(VoiceState.trouble("stt").contains("speech recognition"))
        #expect(VoiceState.trouble("llm").contains("AI model"))
        #expect(VoiceState.trouble("sts").contains("AI model"))
        #expect(VoiceState.trouble("tts").contains("voice synthesis"))
        #expect(VoiceState.trouble("edge") == "Something went wrong on the agent's side.")
    }

    /// Hanging up while the call is still being joined takes the agent off it once the voice
    /// session is made: the agent may be on the call by then.
    @Test func hangingUpWhileTheCallIsJoinedTakesTheAgentOffIt() async {
        let made = Turnstile()
        let left = Count()
        let state = VoiceState(
            createVoiceSession: {
                await made.pass()
                return Self.voice()
            },
            onLeave: { left.count += 1 })
        state.start()
        #expect(await until { made.arrived == 1 })

        state.hangUp()
        made.open()
        await state.close()

        #expect(left.count == 1)
        #expect(state.phase == .idle)
    }

    /// Joining again right after hanging up waits until the agent is off the call, so it is put
    /// back on after, not before.
    @Test func joiningAgainRightAfterHangingUpWaitsForTheHangUp() async {
        let leaving = Turnstile()
        let made = Count()
        let state = VoiceState(
            createVoiceSession: {
                made.count += 1
                return Self.voice()
            },
            onLeave: { await leaving.pass() })
        state.start()
        #expect(await until { made.count == 1 && state.phase == .failed })
        state.hangUp()
        #expect(await until { leaving.arrived == 1 })

        state.start()
        #expect(await !until(1) { made.count == 2 }, "not joined again while the agent is taken off the call")
        leaving.open()
        #expect(await until { made.count == 2 })
        await state.close()
    }

    /// Joining again after the call failed leaves the one that failed, rather than following both.
    @Test func joiningAgainAfterTheCallFailedLeavesTheFailedOne() async {
        let made = Made()
        let state = VoiceState(createVoiceSession: {
            let voice = Self.voice()
            made.voices.append(voice)
            return voice
        })
        state.start()
        #expect(await until { state.phase == .failed })

        state.start()
        #expect(await until { made.voices.count == 2 && made.voices[0].session.conversation.state == .ended })
        await state.close()
    }

    /// The tools the agent calls on the call show, finished ones too, until it starts to talk, and
    /// after that only while they run: on a call the router counts the agent on an answer until it
    /// stops talking, so the answer is never done while it is said. What was answered in writing
    /// before the call shows its calls in the chat, not here.
    @Test func theToolsTheAgentCallsOnTheCallShowUntilItTalks() async throws {
        let server = try ScriptedServer()
        defer { server.listener.cancel() }
        let url = try #require(try await server.addresses.first(where: { @Sendable _ in true }))
        let backend = Backend(url: url, customerID: "test")
        backend.setUser(User(id: "john"), token: "unread")
        let session = AgentSession(
            backend: backend,
            session: Session(
                .init(
                    agentId: "test", callId: "test", callType: "agent", createdAt: Date(), id: "test",
                    modality: .text, state: .live, text: true, userId: "john")),
            tools: [])
        await session.start()
        func call(_ id: String, _ turn: String, _ status: String, ms: Int = 0) -> String {
            let type = status == "in_progress" ? "started" : "finished"
            return #"{"type":"tool_call.\#(type)","tool_call_id":"\#(id)","tool":"look_up_order","turn_id":"\#(turn)","status":"\#(status)","started_at":"2026-11-18T12:00:00Z","duration_ms":\#(ms)}"#
        }
        try await server.send(#"{"type":"responding","turn_id":"t0"}"#)
        try await server.send(call("c0", "t0", "in_progress"))
        #expect(await until { session.turns.contains { $0.id == "t0" } })

        // Its join fails, with no Stream key to make a video client with; the session is followed
        // all the same.
        let state = VoiceState(createVoiceSession: { VoiceSession(session, holding: .watching) })
        state.start()
        #expect(await until { state.phase == .failed })
        #expect(state.toolCalls.isEmpty, "the call answered in writing is the chat's")

        try await server.send(#"{"type":"heard","text":"Where is my order?"}"#)
        try await server.send(#"{"type":"responding","turn_id":"t1"}"#)
        try await server.send(call("c1", "t1", "in_progress"))
        #expect(await until { state.toolCalls.map(\.id) == ["c1"] })
        #expect(state.toolCalls.first?.status == .running)
        try await server.send(call("c1", "t1", "success", ms: 840))
        #expect(await until { state.toolCalls.map(\.status) == [.completed] }, "done, while the agent said nothing")
        #expect(state.toolCalls.first?.duration == 0.84)

        // As on a call: the agent says it is on it as it calls the next tool.
        try await server.send(#"{"type":"response_delta","turn_id":"t1","text":"Just a second."}"#)
        try await server.send(call("c2", "t1", "in_progress"))
        #expect(
            await until { state.toolCalls.map(\.id) == ["c2"] },
            "the done call goes once the agent talks, the running one shows")
        try await server.send(call("c2", "t1", "success", ms: 300))
        #expect(await until { state.toolCalls.isEmpty }, "it goes once it ends while the agent talks")

        // The router counts the agent on the answer while it talks, so the turn ends with work
        // still pending, and the answer is a turn that carries it on.
        try await server.send(#"{"type":"responded","turn_id":"t1","text":"Just a second.","pending_work":true}"#)
        try await server.send(#"{"type":"responding","turn_id":"t2","continues":"t1"}"#)
        try await server.send(#"{"type":"response_delta","turn_id":"t2","text":"It ships today."}"#)
        #expect(await until { session.turns.contains { $0.id == "t2" && !$0.text.isEmpty } })
        #expect(state.toolCalls.isEmpty)
        await state.close()
        await session.close()
    }

    /// On a call the router says the question of a tool this device declared with an approval,
    /// and only a spoken yes runs the call, so its row says to answer out loud until then. A
    /// connector's call waiting for approval is not asked out loud, and says nothing of the kind.
    @Test func aToolsQuestionOnTheCallIsAnsweredOutLoud() async throws {
        let server = try ScriptedServer()
        defer { server.listener.cancel() }
        let url = try #require(try await server.addresses.first(where: { @Sendable _ in true }))
        let backend = Backend(url: url, customerID: "test")
        backend.setUser(User(id: "john"), token: "unread")
        let weather = AgentTool(
            name: "get_local_weather", description: "The weather where the phone is",
            displayTitle: "Checking the weather where you are",
            approval: .init(title: "Share your location for the weather?")
        ) { _ in "Sunny" }
        let session = AgentSession(
            backend: backend,
            session: Session(
                .init(
                    agentId: "test", callId: "test", callType: "agent", createdAt: Date(), id: "test",
                    modality: .text, state: .live, text: true, userId: "john")),
            tools: [weather])
        await session.start()
        let state = VoiceState(createVoiceSession: { VoiceSession(session, holding: .watching) })
        state.start()
        #expect(await until { state.phase == .failed })

        func call(_ id: String, _ tool: String, _ type: String, _ status: String, asking question: String) -> String {
            #"{"type":"tool_call.\#(type)","tool_call_id":"\#(id)","tool":"\#(tool)","turn_id":"t1","status":"\#(status)","progress":"\#(question)","started_at":"2026-11-18T12:00:00Z","duration_ms":0}"#
        }
        try await server.send(#"{"type":"heard","text":"What's the weather here?"}"#)
        try await server.send(#"{"type":"responding","turn_id":"t1"}"#)
        try await server.send(
            call("c1", "get_local_weather", "started", "waiting", asking: "Share your location for the weather?"))
        try await server.send(
            call("c2", "github_create_issue", "started", "waiting", asking: "Allow GitHub to run create_issue?"))
        #expect(await until { state.toolCalls.map(\.id) == ["c1", "c2"] })
        #expect(state.toolCalls.map(\.isAskedAloud) == [true, false])
        #expect(state.toolCalls.first?.voiceDetail == "Say yes or no")
        #expect(state.toolCalls.last?.voiceDetail != "Say yes or no", "the router waits for a tap on a connector's")

        // The person said yes: the call runs.
        try await server.send(call("c1", "get_local_weather", "progress", "in_progress", asking: ""))
        #expect(await until { state.toolCalls.first?.status == .running })
        #expect(state.toolCalls.first?.isAskedAloud == false)
        #expect(state.toolCalls.first?.voiceDetail != "Say yes or no")
        await state.close()
        await session.close()
    }

    /// A voice session on a session nothing opened, whose join fails at once: there is no Stream
    /// key to build a video client with. Leaving it detaches its session.
    private static func voice() -> VoiceSession {
        let backend = Backend(url: URL(string: "http://127.0.0.1:9")!, customerID: "test")
        backend.setUser(User(id: "john"), token: "unread")
        let session = AgentSession(
            backend: backend,
            session: Session(
                .init(
                    agentId: "test", callId: "test", callType: "agent", createdAt: Date(), id: "test",
                    modality: .text, state: .live, text: true, userId: "john")),
            tools: [])
        return VoiceSession(session, holding: .watching)
    }

    @Test func aPreviewStartsMutesAndHangsUp() {
        let state = VoiceState.preview(phase: .idle)
        #expect(!state.isActive)

        state.start()
        #expect(state.isActive)
        #expect(state.phase == .listening)

        state.toggleMute()
        #expect(state.isMuted)

        state.hangUp()
        #expect(!state.isActive)
        #expect(state.phase == .idle)
    }
}

/// Holds whoever passes until the test opens it, counting them.
@MainActor
private final class Turnstile {
    private(set) var arrived = 0
    private var isOpen = false
    private var waiting: [CheckedContinuation<Void, Never>] = []

    func pass() async {
        arrived += 1
        guard !isOpen else { return }
        await withCheckedContinuation { waiting.append($0) }
    }

    func open() {
        isOpen = true
        waiting.forEach { $0.resume() }
        waiting = []
    }
}

@MainActor
private final class Count {
    var count = 0
}

@MainActor
private final class Made {
    var voices: [VoiceSession] = []
}
