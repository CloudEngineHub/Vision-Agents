import AVFoundation
import Combine
import Foundation
import StreamAgentsCore
import StreamCore
import StreamVideo
import StreamWebRTC

/// A call with an agent as a screen of your own shows it: where the call is, how loud whoever is
/// talking is, a caption of what is being said, the tools the agent calls, and a tool's question
/// waiting for the person.
///
/// Make one with `create`, which makes its `VoiceSession` when `start()` is called, once the
/// microphone is allowed; an `AgentSessionState`'s `voice` carries its own conversation on over
/// the session's call. Keep it for as long as the screen shows it; `close()` leaves the call.
///
/// The phase follows the call's audio as well as the session: a reply is written before it is
/// spoken, so the agent is speaking while its voice is heard, not while its reply is written.
/// A phase settles a moment before it shows, so it does not flicker between words.
@MainActor
public final class VoiceState: ObservableObject {
    @Published public private(set) var phase: CallConnectionState = .idle
    @Published public private(set) var isMuted = false
    /// Whether this device is on the call.
    @Published public private(set) var isCallJoined = false
    @Published public private(set) var caption: VoiceCaption?
    /// The question a tool asks before its call runs, waiting for `decideTool`.
    @Published public private(set) var pendingApproval: ToolApproval?
    /// The tool calls of the agent's answer on the call, as the chat shows them: all of them until
    /// the agent starts to talk, then only those still running, and none once the answer is done.
    /// A call whose question the router said out loud, waiting for a spoken yes, is `isAskedAloud`.
    @Published public private(set) var toolCalls: [ToolCall] = []
    /// What went wrong, for a person to read, or nil. A failure of the agent's speech
    /// recognition, model or voice shows here while the call stays up.
    @Published public private(set) var error: String?
    /// How loud whoever is talking is, from 0 to 1, measured from every 10 ms of the call's audio:
    /// the agent while it speaks, the person while they do, and nil otherwise.
    @Published public private(set) var audioLevel: Double?

    /// Whether a call is being joined or is on.
    public var isActive: Bool { phase.isActive }

    private let mode: Mode
    private var voice: VoiceSession?
    /// Joining the call, which hands over the voice session it made once `leave` cancelled it:
    /// the agent may be on the call by then.
    private var starting: Task<VoiceSession?, Never>?
    private var metering: Task<Void, Never>?
    private var ticking: Task<Void, Never>?
    private var leaving: Task<Void, Never>?
    private var following: Set<AnyCancellable> = []
    /// When each tool call shown began, on this device's clock.
    private var toolCallStarts: [String: Date] = [:]
    private let requests = Requests()

    private enum Mode {
        case live(create: @MainActor () async throws -> VoiceSession, onLeave: (@MainActor () async -> Void)?)
        case preview(Preview)
    }

    private struct Preview {
        let onStart: @MainActor () -> Void
        let onHangUp: @MainActor () -> Void
        let onDecideTool: @MainActor (_ toolCallID: String, _ allowed: Bool) -> Void
    }

    init(
        createVoiceSession: @escaping @MainActor () async throws -> VoiceSession,
        onLeave: (@MainActor () async -> Void)? = nil
    ) {
        mode = .live(create: createVoiceSession, onLeave: onLeave)
    }

    private init(preview: Preview) {
        mode = .preview(preview)
    }

    /// Makes a voice state whose `start()` joins the call of the `VoiceSession` that
    /// `createVoiceSession` makes, such as with `VoiceSession.start` or `VoiceSession.attach`.
    public static func create(
        _ createVoiceSession: @escaping @MainActor () async throws -> VoiceSession
    ) -> VoiceState {
        VoiceState(createVoiceSession: createVoiceSession)
    }

    /// A voice state with no call behind it, for SwiftUI previews and UI tests. `start()`
    /// listens, and `hangUp()` and `end()` go back to idle.
    public static func preview(
        phase: CallConnectionState = .speaking,
        isMuted: Bool = false,
        isCallJoined: Bool? = nil,
        caption: VoiceCaption? = nil,
        pendingApproval: ToolApproval? = nil,
        toolCalls: [ToolCall] = [],
        error: String? = nil,
        audioLevel: Double? = 0.55,
        onStart: @escaping @MainActor () -> Void = {},
        onHangUp: @escaping @MainActor () -> Void = {},
        onDecideTool: @escaping @MainActor (_ toolCallID: String, _ allowed: Bool) -> Void = { _, _ in }
    ) -> VoiceState {
        let state = VoiceState(preview: Preview(onStart: onStart, onHangUp: onHangUp, onDecideTool: onDecideTool))
        state.phase = phase
        state.isMuted = isMuted
        state.isCallJoined = isCallJoined ?? phase.isActive
        state.caption = caption
        state.pendingApproval = pendingApproval
        state.toolCalls = toolCalls
        state.error = error
        state.audioLevel = audioLevel
        return state
    }

    /// Makes the voice session and joins its call. Call it once the microphone is allowed. A call
    /// being joined or on is left as it is.
    public func start() {
        guard !isActive else { return }
        switch mode {
        case .preview(let preview):
            phase = .listening
            isCallJoined = true
            error = nil
            preview.onStart()
        case .live(let create, _):
            // A call that failed is left before it is joined again, and a hang-up still under way
            // is waited for, so the agent is put on the call after it was taken off, not before.
            let failed = voice
            voice = nil
            starting?.cancel()
            starting = nil
            stopMetering()
            following = []
            requests.cancelAll()
            let leaving = leaving
            phase = .connecting
            error = nil
            caption = nil
            toolCalls = []
            starting = Task { [weak self] in
                await failed?.leave()
                await leaving?.value
                guard !Task.isCancelled else { return nil }
                do {
                    let voice = try await create()
                    guard let self else {
                        await voice.leave()
                        return nil
                    }
                    // Hung up meanwhile: `leave` leaves it.
                    guard !Task.isCancelled else { return voice }
                    self.voice = voice
                    self.follow(voice)
                    await voice.join()
                } catch {
                    guard let self, let failure = AgentsError(reporting: error) else { return nil }
                    self.phase = .failed
                    self.isCallJoined = false
                    self.error =
                        failure.isOffline
                        ? "You're offline. Check your internet connection and tap to retry." : failure.localizedDescription
                }
                return nil
            }
        }
    }

    /// Turns this device's microphone off or on. The agent stays on the call either way.
    public func setMuted(_ muted: Bool) {
        switch mode {
        case .preview:
            isMuted = muted
        case .live:
            guard let voice else { return }
            requests.run { await voice.setMuted(muted) }
        }
    }

    public func toggleMute() {
        setMuted(!isMuted)
    }

    /// Leaves the call. An `AgentSessionState`'s voice takes the agent back to writing, and a
    /// voice session made with `VoiceSession.start` is closed.
    public func hangUp() {
        leave(endingSession: false)
    }

    /// Leaves the call and ends the session, for everybody on it.
    public func end() {
        leave(endingSession: true)
    }

    /// Allows or declines the tool call `toolCallID`, which waits for the person. Its
    /// `pendingApproval` shows the answer on its way, and that it failed if it could not be sent.
    public func decideTool(_ toolCallID: String, allowed: Bool) {
        if case .preview(let preview) = mode {
            preview.onDecideTool(toolCallID, allowed)
            return
        }
        guard let session = voice?.session else { return }
        if pendingApproval?.id == toolCallID {
            pendingApproval?.isSending = true
            pendingApproval?.failed = false
        }
        requests.run { [weak self] in
            do {
                try await session.decide(toolCallID, allowed: allowed)
            } catch is CancellationError {
            } catch {
                guard let self, self.pendingApproval?.id == toolCallID else { return }
                self.pendingApproval?.isSending = false
                self.pendingApproval?.failed = true
            }
        }
    }

    /// Leaves the call, as `hangUp()` does, and waits until it is left.
    public func close() async {
        guard case .live = mode else { return }
        leave(endingSession: false)
        await leaving?.value
    }

    private func leave(endingSession: Bool) {
        if case .preview(let preview) = mode {
            phase = .idle
            isCallJoined = false
            caption = nil
            audioLevel = nil
            preview.onHangUp()
            return
        }
        guard case .live(_, let onLeave) = mode else { return }
        let starting = starting
        starting?.cancel()
        self.starting = nil
        stopMetering()
        following = []
        requests.cancelAll()
        phase = .idle
        isMuted = false
        isCallJoined = false
        caption = nil
        pendingApproval = nil
        toolCalls = []
        let joined = voice
        voice = nil
        guard joined != nil || starting != nil else { return }
        let before = leaving
        leaving = Task {
            await before?.value
            // A call still being joined is left once its voice session is made. One never made can
            // still have put the agent on the call.
            var voice = joined
            if voice == nil {
                voice = await starting?.value
            }
            guard let voice else {
                if !endingSession {
                    await onLeave?()
                }
                return
            }
            if endingSession {
                await voice.end()
            } else {
                await voice.leave()
                await onLeave?()
            }
        }
    }

    private func follow(_ voice: VoiceSession) {
        // What was said before the call, in writing, shows its calls in the chat, not here.
        let earlier = Set(voice.session.turns.map(\.id))
        toolCallStarts = [:]
        // Each is published from the main actor before the voice session holds it, so the value
        // handed over is what is read.
        voice.$call
            .sink { [weak self] call in MainActor.assumeIsolated { self?.joined(call, on: voice) } }
            .store(in: &following)
        voice.$isMuted
            .sink { [weak self] muted in MainActor.assumeIsolated { self?.isMuted = muted } }
            .store(in: &following)
        voice.$failure
            .sink { [weak self] failure in
                MainActor.assumeIsolated {
                    guard let self, let failure else { return }
                    self.phase = .failed
                    self.error = failure.localizedDescription
                }
            }
            .store(in: &following)
        voice.session.$approvals
            .sink { [weak self] approvals in MainActor.assumeIsolated { self?.asked(approvals.first) } }
            .store(in: &following)
        voice.session.$conversation
            .sink { [weak self] conversation in
                MainActor.assumeIsolated { self?.calling(conversation, excluding: earlier, on: voice.session) }
            }
            .store(in: &following)
        voice.session.on(.error) { [weak self] event in
            self?.error = Self.trouble(event.string("context"))
        }
        .store(in: &following)
        // The agent hearing, answering or speaking again is the trouble over.
        for kind in [AgentEvent.Kind.heard, .responding, .spoke] {
            voice.session.on(kind) { [weak self] _ in
                guard let self, self.phase != .failed else { return }
                self.error = nil
            }
            .store(in: &following)
        }
    }

    private func joined(_ call: Call?, on voice: VoiceSession) {
        isCallJoined = call != nil
        stopMetering()
        if let call {
            meter(call, on: voice)
        }
    }

    private func calling(_ conversation: Conversation, excluding earlier: Set<String>, on session: AgentSession) {
        var calls = ToolCall.latestAnswer(in: conversation, excluding: earlier, startedAt: &toolCallStarts)
        // On a call the router says the question of a tool of this session that asks first, and
        // listens for the yes. Another call waiting for approval, such as a connector's, is not
        // asked out loud.
        for index in calls.indices where calls[index].status == .awaitingApproval {
            calls[index].isAskedAloud = session.tools[calls[index].name]?.approval != nil
        }
        if toolCalls != calls {
            toolCalls = calls
        }
    }

    private func asked(_ request: ToolApprovalRequest?) {
        guard let request else {
            pendingApproval = nil
            return
        }
        let shown = pendingApproval?.id == request.id ? pendingApproval : nil
        pendingApproval = ToolApproval(
            id: request.id, title: request.approval.title, message: request.approval.message ?? "",
            reason: request.reason.nonBlank, allowTitle: request.approval.allowTitle.nonBlank ?? "Allow",
            declineTitle: request.approval.declineTitle.nonBlank ?? "Decline", isSending: shown?.isSending ?? false,
            failed: shown?.failed ?? false)
    }

    /// Hears the call's audio, and thirty times a second works out the phase, the level and the
    /// caption from it and from the conversation. What was said before the call, in writing,
    /// is neither captioned nor waited on.
    private func meter(_ call: Call, on voice: VoiceSession) {
        let agentMeter = VoiceMeter(audible: 0.04)
        let personMeter = VoiceMeter(audible: 0.02)
        let earlier = Set(voice.session.turns.map(\.id))
        let metering = Task { await Self.listen(to: call, agent: agentMeter, person: personMeter) }
        self.metering = metering
        ticking = Task { [weak self] in
            // Hearing the call holds it, so it stops with the ticks: once the call changes or
            // nobody holds this state any more.
            defer { metering.cancel() }
            let start = ProcessInfo.processInfo.systemUptime
            var phases = VoicePhases(now: start)
            var captions = VoiceCaptionTracker()
            var last = start
            while !Task.isCancelled {
                // Held only for the tick, so a state nobody holds any more is let go.
                guard let self, voice.call === call else { return }
                let now = ProcessInfo.processInfo.systemUptime
                let agent = agentMeter.read()
                let person = personMeter.read()
                let conversation = voice.session.conversation
                let turn = VoicePhases.liveTurn(in: conversation.turns, excluding: earlier)
                let phase = phases.update(
                    agentIsAudible: agent != nil, personSpeaking: call.state.localParticipant?.isSpeaking == true,
                    state: conversation.state, turn: turn, now: now)
                let caption = captions.update(
                    turn: turn, agentIsAudible: agent != nil, agentIsAnswering: conversation.state.isAnswering, now: now,
                    elapsed: now - last)
                let level: Double? =
                    switch phase {
                    case .speaking: agent ?? 0
                    case .listening: person ?? 0
                    default: nil
                    }
                self.show(phase, level: level, caption)
                last = now
                try? await Task.sleep(nanoseconds: 33_000_000)
            }
        }
    }

    private func show(_ phase: CallConnectionState, level: Double?, _ caption: VoiceCaption?) {
        if audioLevel != level {
            audioLevel = level
        }
        guard self.phase != .failed else { return }
        if self.phase != phase {
            self.phase = phase
        }
        if self.caption != caption {
            self.caption = caption
        }
    }

    private func stopMetering() {
        metering?.cancel()
        ticking?.cancel()
        metering = nil
        ticking = nil
        audioLevel = nil
    }

    /// Meters this device's microphone as the call's audio filter, which reads each frame after
    /// WebRTC's processing and leaves it as it was, and the agent's voice from its track, which
    /// can change when the call resubscribes.
    private static func listen(to call: Call, agent: VoiceMeter, person: VoiceMeter) async {
        call.setAudioFilter(person.filter)
        var metered: RTCAudioTrack?
        defer {
            metered?.remove(agent.renderer)
            call.setAudioFilter(nil)
        }
        for await participants in call.state.$remoteParticipants.values {
            let track = participants.first(where: \.hasAudio)?.audioTrack
            guard track !== metered else { continue }
            metered?.remove(agent.renderer)
            track?.add(agent.renderer)
            metered = track
        }
    }

    /// What failed on the agent's side, by the part of it the router named, for a person.
    static func trouble(_ context: String) -> String {
        switch context {
        case "stt": "Couldn't hear you right now: speech recognition isn't working."
        case "llm", "sts": "Couldn't answer right now: the AI model isn't working."
        case "tts": "Couldn't speak right now: voice synthesis isn't working."
        default: "Something went wrong on the agent's side."
        }
    }
}

/// The phase of a call as it shows: what the call's audio and the conversation say it is, once
/// that has held long enough not to flicker.
struct VoicePhases {
    private(set) var phase = CallConnectionState.ready
    private var since: TimeInterval
    private var wanted = CallConnectionState.ready
    private var wantedSince: TimeInterval
    /// The agent turn last heard spoken, and the one last written and when.
    private var spokenTurn: String?
    private var writtenTurn: String?
    private var writtenAt: TimeInterval

    /// How long a phase shows at least.
    static let least: TimeInterval = 0.4
    /// How long a phase has to be wanted before it shows: longer for nothing happening, so a
    /// pause between words is not the agent done.
    static let settle: TimeInterval = 0.15
    static let settleOnReady: TimeInterval = 0.8
    /// How long a reply written and not heard yet counts as the agent thinking.
    static let awaitingVoice: TimeInterval = 10

    init(now: TimeInterval) {
        since = now
        wantedSince = now
        writtenAt = now
    }

    mutating func update(
        agentIsAudible: Bool, personSpeaking: Bool, state: Conversation.State, turn: Turn?, now: TimeInterval
    ) -> CallConnectionState {
        if let turn, turn.speaker.isAgent, turn.id != writtenTurn {
            writtenTurn = turn.id
            writtenAt = now
        }
        if agentIsAudible, let turn, turn.speaker.isAgent {
            spokenTurn = turn.id
        }
        let target = Self.target(
            agentIsAudible: agentIsAudible, personSpeaking: personSpeaking, state: state,
            latestTurnIsUser: turn.map { !$0.speaker.isAgent } ?? false,
            awaitingVoiceForReply: turn.map { $0.id != spokenTurn && now - writtenAt < Self.awaitingVoice } ?? false)
        if target != wanted {
            wanted = target
            wantedSince = now
        }
        let settle = wanted == .ready ? Self.settleOnReady : Self.settle
        if wanted != phase, now - since >= Self.least, now - wantedSince >= settle {
            phase = wanted
            since = now
        }
        return phase
    }

    /// The phase the call is in right now: speaking while the agent is heard, listening while the
    /// person talks, working or thinking while the agent answers or its reply waits to be
    /// spoken, and otherwise ready.
    static func target(
        agentIsAudible: Bool, personSpeaking: Bool, state: Conversation.State, latestTurnIsUser: Bool,
        awaitingVoiceForReply: Bool
    ) -> CallConnectionState {
        if agentIsAudible { return .speaking }
        if personSpeaking || state == .listening { return .listening }
        if case .working(let skills) = state { return .working(skills) }
        if state == .responding || latestTurnIsUser || awaitingVoiceForReply { return .thinking }
        return .ready
    }

    /// The latest turn, unless it was there before the call.
    static func liveTurn(in turns: [Turn], excluding earlier: Set<String>) -> Turn? {
        guard let last = turns.last, !earlier.contains(last.id) else { return nil }
        return last
    }
}

/// What is being said on a call, as a caption: the agent's reply revealed at the pace of its
/// voice, counting the time its audio is heard, rather than as it is written, and what the
/// person said once it is transcribed, fading a moment after the talking stops.
struct VoiceCaptionTracker {
    private var caption: VoiceCaption?
    private var turnID: String?
    private var spoken: TimeInterval = 0
    private var lastAudible: TimeInterval = -.infinity
    private var lastChange: TimeInterval = -.infinity

    /// About how fast the agent speaks, in characters a second.
    static let pace: Double = 15
    /// How long a caption stays up once nothing new is being said.
    static let linger: TimeInterval = 2.5
    /// How long the agent has to be quiet, with its reply written, for the reply to be over.
    static let finished: TimeInterval = 1.5

    mutating func update(
        turn: Turn?, agentIsAudible: Bool, agentIsAnswering: Bool, now: TimeInterval, elapsed: TimeInterval
    ) -> VoiceCaption? {
        var next: VoiceCaption?
        if let turn, turn.speaker.isAgent {
            if turn.id != turnID {
                turnID = turn.id
                spoken = 0
            }
            if agentIsAudible {
                spoken += elapsed
                lastAudible = now
            }
            // Once the agent has stopped for good, the rest shows, so a reply never ends half
            // captioned.
            let isOver = spoken > 0 && !agentIsAnswering && now - lastAudible > Self.finished
            let said = Self.said(turn.text, isOver ? turn.text.count : min(turn.text.count, Int(spoken * Self.pace)))
            next = said.isEmpty ? nil : VoiceCaption(text: said, isUser: false)
        } else if let turn {
            let said = Self.said(turn.text, turn.text.count)
            next = said.isEmpty ? nil : VoiceCaption(text: said, isUser: true)
        }
        if let next, next.text != caption?.text || next.isUser != caption?.isUser {
            caption = next
            lastChange = now
        }
        guard var shown = caption else { return nil }
        shown.isVisible = agentIsAudible || now - lastChange < Self.linger
        return shown
    }

    /// What has been said of `text` once its first `count` characters have: whole words only.
    static func said(_ text: String, _ count: Int) -> String {
        var said = String(text.prefix(count))
        if count < text.count {
            said = said.lastIndex(where: \.isWhitespace).map { String(said[..<$0]) } ?? ""
        }
        return said.trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

/// How loud one side of a call is, measured from its audio as it flows.
///
/// The call's own audio levels arrive a few times a second, too coarse to move with the words.
/// This hears every 10 ms of audio instead. The agent is heard through `renderer`, added to its
/// track; this device's microphone through `filter`, set on the call as its audio filter, which
/// reads the audio after WebRTC's processing and passes it on unchanged. Both are called on
/// WebRTC's audio threads, and read on the main actor.
final class VoiceMeter: Sendable {
    private struct Window {
        var sumOfSquares: Float = 0
        var samples = 0
        var lastAudible: TimeInterval = -.infinity
    }

    /// How long a voice counts as talking after it was last heard, so the gaps between words read
    /// as pauses rather than the end of what is being said.
    private static let hold: TimeInterval = 0.6

    let renderer: TrackRenderer
    let filter: MicrophoneFilter
    private let window: AllocatedUnfairLock<Window>

    /// - Parameter audible: The level, from 0 to 1, below which the voice counts as silent.
    init(audible: Float) {
        let window = AllocatedUnfairLock(Window())
        let measure: @Sendable (Float, Int) -> Void = { sumOfSquares, samples in
            guard samples > 0 else { return }
            let level = Self.level(sumOfSquares: sumOfSquares, samples: samples)
            let now = ProcessInfo.processInfo.systemUptime
            window.withLock { window in
                window.sumOfSquares += sumOfSquares
                window.samples += samples
                if level > audible {
                    window.lastAudible = now
                }
            }
        }
        self.window = window
        renderer = TrackRenderer(measure: measure)
        filter = MicrophoneFilter(measure: measure)
    }

    /// The voice's level since the last reading, from 0 to 1, or nil when it is not talking.
    func read() -> Double? {
        let now = ProcessInfo.processInfo.systemUptime
        return window.withLock { window in
            defer {
                window.sumOfSquares = 0
                window.samples = 0
            }
            guard now - window.lastAudible < Self.hold else { return nil }
            guard window.samples > 0 else { return 0 }
            return Double(Self.level(sumOfSquares: window.sumOfSquares, samples: window.samples))
        }
    }

    /// RMS scaled so normal speech peaks near 1.
    private static func level(sumOfSquares: Float, samples: Int) -> Float {
        min(1, (sumOfSquares / Float(samples)).squareRoot() * 4.2)
    }

    /// The agent's audio, as its track plays.
    final class TrackRenderer: NSObject, RTCAudioRenderer, Sendable {
        private let measure: @Sendable (Float, Int) -> Void

        fileprivate init(measure: @escaping @Sendable (Float, Int) -> Void) {
            self.measure = measure
        }

        func render(pcmBuffer: AVAudioPCMBuffer) {
            let frames = Int(pcmBuffer.frameLength)
            if let channel = pcmBuffer.floatChannelData?[0] {
                measure(sumOfSquares(frames) { channel[$0] }, frames)
            } else if let channel = pcmBuffer.int16ChannelData?[0] {
                measure(sumOfSquares(frames) { Float(channel[$0]) / 32768 }, frames)
            }
        }
    }

    /// This device's microphone, after WebRTC's processing. Its samples are WebRTC's, scaled to
    /// 16-bit range, and pass through unchanged.
    struct MicrophoneFilter: AudioFilter {
        let id = "io.getstream.agents.VoiceMeter"
        private let measure: @Sendable (Float, Int) -> Void

        fileprivate init(measure: @escaping @Sendable (Float, Int) -> Void) {
            self.measure = measure
        }

        func applyEffect(to audioBuffer: inout RTCAudioBuffer) {
            let frames = Int(audioBuffer.frames)
            let channel = audioBuffer.rawBuffer(forChannel: 0)
            measure(sumOfSquares(frames) { channel[$0] / 32768 }, frames)
        }
    }
}

private func sumOfSquares(_ frames: Int, sample: (Int) -> Float) -> Float {
    var sum: Float = 0
    for index in 0..<frames {
        let value = sample(index)
        sum += value * value
    }
    return sum
}
