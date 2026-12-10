import Combine
import Foundation
import StreamCore

/// A conversation with an agent as a screen of your own shows it: its messages, what the agent
/// is doing, whether the session is open and the device online, the tool calls of the answer
/// under way, and, with `StreamAgentsVoice`, `voice`, which carries the same conversation on
/// over a call.
///
/// It opens the session itself and follows it: the Stream Chat channel the conversation is kept
/// in, or, for an incognito session, its socket. Make one with `connect`, or with `fromSession`
/// for a session already open, and keep it for as long as the screen shows it, such as in a
/// `@StateObject`; `close()` ends it.
///
/// ```swift
/// let state = AgentSessionState.connect {
///     try await agents.agent("support").sessions.create()
/// }
/// ```
///
/// What the person asks shows at once, as a message of theirs, until the conversation shows it.
@MainActor
public final class AgentSessionState: ObservableObject {
    @Published public fileprivate(set) var connection: SessionConnectionState = .connecting
    /// The conversation, oldest first: the question being sent last, and each tool call's
    /// answer on its way, or failed, on its card.
    @Published public fileprivate(set) var messages: [AIMessage] = [] {
        didSet {
            let any = !messages.isEmpty
            if hasMessages != any {
                hasMessages = any
            }
        }
    }
    /// Whether the conversation has any message.
    @Published public fileprivate(set) var hasMessages = false
    @Published public fileprivate(set) var status: ThinkingStatus = .idle
    /// Whether the channel holds messages before the oldest one loaded: `loadOlderMessages()`.
    @Published public fileprivate(set) var hasOlderMessages = false
    /// Whether the device lost the network, or the session failed for want of it.
    @Published public fileprivate(set) var isOffline = false
    /// The tool calls of the answer the agent is working on, every one since the person last
    /// spoke, before they show on its reply: all of them until it starts to write, then only those
    /// not finished. Empty once the agent is done.
    @Published public fileprivate(set) var activeToolCalls: [ToolCall] = []
    /// The session, once it is open.
    @Published public fileprivate(set) var session: AgentSession?
    /// The conversation's voice once `StreamAgentsVoice` made it, and how `close()` leaves its
    /// call. The call itself is Stream Video's, which only that product links.
    package var voiceSlot: (voice: AnyObject, close: @MainActor () async -> Void)?

    /// What answers the actions: the session, or for a preview, a script.
    fileprivate var driver: (any Driver)?

    fileprivate init() { /* Made by `connect`, `fromSession` and `preview`. */ }

    /// Whether it is a preview, with no session behind it.
    package var isPreview: Bool { driver is PreviewChat }

    /// The session, open and on its call, for `StreamAgentsVoice`'s `voice`: the agent is put on
    /// the call unless it is there, and a session that could not be opened is opened again first.
    package func sessionOnCall() async throws -> AgentSession {
        guard let driver else { throw CancellationError() }
        return try await driver.sessionOnCall()
    }

    /// The call was hung up: the agent goes back to writing.
    package func callLeft() async { await driver?.callLeft() }

    /// Asks the agent `text`, with the photos at `attachments`, each shrunk to 1280 pixels on
    /// its longest side; any other file fails the question. A question with no text and nothing
    /// attached is not asked. A session not opened yet is opened first.
    ///
    /// - Parameters:
    ///   - reasoningEffort: How long the model may think first, one of the efforts the session's
    ///     model accepts, such as `high`. Nil leaves the session's own.
    ///   - uiAction: What the person did in the UI an earlier reply showed, which `text` says in
    ///     their words.
    public func createResponse(
        _ text: String, attachments: [URL] = [], reasoningEffort: String? = nil, uiAction: [String: RawJSON]? = nil
    ) {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty || !attachments.isEmpty else { return }
        driver?.send(
            SessionChat.Attempt(text: text, attachments: attachments, reasoningEffort: reasoningEffort, uiAction: uiAction))
    }

    /// Opens the session of a state made with `startsImmediately` false, before the first
    /// question needs it, such as while the person writes it. Does nothing once it is open or
    /// being opened.
    public func open() { driver?.open() }

    /// Stops the answer under way. What was written so far stays.
    public func interrupt() { driver?.interrupt() }

    /// Opens the session again when it could not be opened or its socket stopped, its
    /// conversation's channel too when that stopped following it, and otherwise asks the last
    /// question again, or dismisses an error asking again cannot help.
    public func retry() { driver?.retry() }

    /// Dismisses the error. A question that could not be sent is taken back with it.
    public func clearError() { driver?.clearError() }

    /// Loads the channel's messages before the oldest one loaded.
    public func loadOlderMessages() { driver?.loadOlderMessages() }

    /// Allows or declines the tool call `toolCallID`, which waits for the person. Its card shows
    /// the answer on its way, and that it failed if it could not be sent.
    public func decideTool(_ toolCallID: String, allowed: Bool) { driver?.decideTool(toolCallID, allowed: allowed) }

    /// Signs the person in at `url` for the connector call `toolCallID` waits on, with the
    /// `signIn` the state was made with. Its card shows the sign-in under way until the router
    /// carries the call on, and that it failed when there is no `signIn` or it threw.
    public func connectTool(_ toolCallID: String, url: URL) { driver?.connectTool(toolCallID, url: url) }

    /// Declines the sign-in the connector call `toolCallID` waits on: the call runs nothing, and
    /// the agent is told the person did not connect.
    public func declineToolAuthorization(_ toolCallID: String) { driver?.declineToolAuthorization(toolCallID) }

    /// Retries a connector sign-in that expired or failed.
    ///
    /// If the call is still waiting for authorization with a launch URL, re-opens that sign-in
    /// flow; otherwise sends a follow-up asking the agent to start a fresh sign-in for the
    /// connector.
    public func retryToolAuthorization(_ call: ToolCall) {
        if call.status == .awaitingAuthorization, let url = call.authorization?.url {
            connectTool(call.id, url: url)
            return
        }
        guard call.authorization?.canRetry == true else { return }
        let target: String = {
            if let provider = call.authorization?.providerName.nonBlank {
                return provider
            }
            if let title = call.authorization?.title.nonBlank {
                let prefix = "connect "
                if title.lowercased().hasPrefix(prefix) {
                    let stripped = String(title.dropFirst(prefix.count)).trimmingCharacters(in: .whitespacesAndNewlines)
                    if !stripped.isEmpty { return stripped }
                }
                return title
            }
            return call.title
        }()
        createResponse("Please try connecting \(target) again.")
    }

    /// Stops following the conversation, leaves the call, and closes the session, or with
    /// `closeOnDispose` false detaches it, leaving it running for whoever else follows it.
    public func close() async { await driver?.close() }

    /// Opens the session `createSession` makes, and follows its conversation.
    ///
    /// - Parameters:
    ///   - closeOnDispose: Whether `close()` ends the session. False detaches it instead, for a
    ///     conversation the person comes back to.
    ///   - startsImmediately: Whether the session opens immediately. False leaves `connection` in
    ///     `.idle` until the first question, `open()`, or voice starts it.
    ///   - signIn: Opens a connector's sign-in page, such as in an `ASWebAuthenticationSession`
    ///     that comes back to the session's `SessionOptions.returnURL`, and says whether the
    ///     person signed in. Without it, a sign-in fails on its card.
    ///   - createSession: Makes the session, such as with `sessions.create` or `sessions.resume`.
    ///     It is called again by `retry()` when the session could not be opened or its socket
    ///     stopped.
    public static func create(
        closeOnDispose: Bool = true,
        startsImmediately: Bool = true,
        signIn: (@MainActor (URL) async throws -> Bool)? = nil,
        createSession: @escaping @MainActor () async throws -> AgentSession
    ) -> AgentSessionState {
        let live = LiveChat(closeOnDispose: closeOnDispose, signIn: signIn, createSession: createSession)
        let state = AgentSessionState()
        live.state = state
        state.driver = live
        if startsImmediately {
            live.start()
        } else {
            state.connection = .idle
        }
        return state
    }

    /// Opens the session `createSession` makes, and follows its conversation.
    ///
    /// Equivalent to ``create(closeOnDispose:startsImmediately:signIn:createSession:)``.
    public static func connect(
        closeOnDispose: Bool = true,
        startsImmediately: Bool = true,
        signIn: (@MainActor (URL) async throws -> Bool)? = nil,
        createSession: @escaping @MainActor () async throws -> AgentSession
    ) -> AgentSessionState {
        create(
            closeOnDispose: closeOnDispose,
            startsImmediately: startsImmediately,
            signIn: signIn,
            createSession: createSession
        )
    }

    /// Follows `session`, already open. With `closeOnDispose` false, `close()` detaches it,
    /// leaving it to whoever opened it.
    public static func fromSession(
        _ session: AgentSession,
        closeOnDispose: Bool = false,
        signIn: (@MainActor (URL) async throws -> Bool)? = nil
    ) -> AgentSessionState {
        create(closeOnDispose: closeOnDispose, signIn: signIn) { session }
    }

    /// A state with no session behind it, for SwiftUI previews and UI tests.
    ///
    /// - Parameter reply: How the agent answers a question: its reply is written a word at a
    ///   time after a moment's thinking, and `interrupt()` stops it. Nil answers nothing.
    public static func preview(
        messages: [AIMessage] = PreviewChat.messages,
        status: ThinkingStatus = .idle,
        activeToolCalls: [ToolCall] = [],
        connection: SessionConnectionState = .ready,
        isOffline: Bool? = nil,
        reply: (@MainActor (String) async throws -> String)? = PreviewChat.reply,
        onSend: @escaping @MainActor (String) -> Void = { _ in },
        onStop: @escaping @MainActor () -> Void = {},
        onRetry: @escaping @MainActor () -> Void = {}
    ) -> AgentSessionState {
        let state = AgentSessionState()
        state.connection = connection
        state.messages = messages
        state.status = status
        state.activeToolCalls = activeToolCalls
        if let isOffline {
            state.isOffline = isOffline
        } else if case .failed(_, _, let offline) = connection {
            state.isOffline = offline
        }
        let preview = PreviewChat(reply: reply, onSend: onSend, onStop: onStop, onRetry: onRetry)
        preview.state = state
        state.driver = preview
        return state
    }
}

/// What answers an `AgentSessionState`'s actions.
@MainActor
fileprivate protocol Driver: AnyObject {
    func send(_ attempt: SessionChat.Attempt)
    func open()
    func interrupt()
    func retry()
    func clearError()
    func loadOlderMessages()
    func decideTool(_ id: String, allowed: Bool)
    func connectTool(_ id: String, url: URL)
    func declineToolAuthorization(_ id: String)
    func sessionOnCall() async throws -> AgentSession
    func callLeft() async
    func close() async
}

/// An `AgentSessionState` following a session: its conversation through `MessageFeed`, which
/// opens its channel and reads each reply whole, what the agent is doing from its socket, and the
/// network through StreamCore's monitor.
@MainActor
private final class LiveChat: Driver {
    weak var state: AgentSessionState?

    private let closeOnDispose: Bool
    private let signIn: (@MainActor (URL) async throws -> Bool)?
    private let createSession: @MainActor () async throws -> AgentSession

    private var chat = SessionChat() {
        didSet { show() }
    }
    private var feed: MessageFeed?
    /// Why the feed's channel stopped following the conversation, which shows as the session
    /// failing.
    private var channelFailure: AgentsError?
    /// When each tool call began, on this device's clock, by its id.
    private var startedAt: [String: Date] = [:]
    private var sessionFailure: AgentsError?
    private var isNetworkGone = false
    private var networkStatus = InternetConnectionStatus.unknown
    /// Let go on `close()`, which is what stops the monitor.
    private var internet: InternetConnection?
    private var watching: AnyCancellable?
    private var following: Set<AnyCancellable> = []
    private var connecting: Task<Void, Never>?
    private var sending: Task<Void, Never>?
    private var loading: Task<Void, Never>?
    private let requests = Requests()
    private var isClosed = false
    /// The latest attempt to open the session. An earlier one can still be waiting, since reading
    /// a channel does not stop when its task is cancelled; it then lets go of what it opened.
    private var attempt = 0

    init(
        closeOnDispose: Bool, signIn: (@MainActor (URL) async throws -> Bool)?,
        createSession: @escaping @MainActor () async throws -> AgentSession
    ) {
        self.closeOnDispose = closeOnDispose
        self.signIn = signIn
        self.createSession = createSession
        let internet = InternetConnection(notificationCenter: NotificationCenter(), monitor: Reconnection().network())
        self.internet = internet
        watching = Self.watch(internet, for: self)
    }

    func start() {
        guard !isClosed else { return }
        connecting?.cancel()
        attempt += 1
        let attempt = attempt
        state?.connection = .connecting
        connecting = Task { [weak self] in await self?.openSession(attempt) }
    }

    func open() {
        guard state?.session == nil, connecting == nil else { return }
        start()
    }

    /// Asks, once the session is open: a question asked before it is shows at once and waits. A
    /// session not opened yet, or that could not be, is opened first.
    func send(_ attempt: SessionChat.Attempt) {
        chat.send(attempt)
        switch state?.connection {
        case .idle, .failed: start()
        default: break
        }
        sending?.cancel()
        sending = Task { [weak self] in
            do {
                await self?.connecting?.value
                guard let session = self?.state?.session else {
                    if case .failed(let message, let cause, _) = self?.state?.connection {
                        throw cause ?? AgentsError.configuration(message)
                    }
                    return
                }
                let encoded = try await MessageFeed.attachments(attempt.attachments)
                try await session.responses.create(
                    attempt.text, images: encoded.images, audio: encoded.audio,
                    reasoningEffort: attempt.reasoningEffort, uiAction: attempt.uiAction)
            } catch {
                guard let failure = AgentsError(reporting: error) else { return }
                self?.chat.failed(attempt, failure)
            }
        }
    }

    func interrupt() {
        chat.stop()
        sending?.cancel()
        sending = nil
        guard let session = state?.session else { return }
        // A reply that ended meanwhile has nothing to stop.
        requests.run { try? await session.interrupt() }
    }

    func retry() {
        if case .failed = state?.connection {
            // A question that could not be sent for want of the session goes once it opens.
            if let unsent = chat.unsent {
                send(unsent)
            } else {
                start()
            }
        } else if state?.session?.failure != nil {
            start()
        } else if case .error = chat.status {
            askAgain()
        } else if state?.isOffline == true {
            start()
        } else {
            askAgain()
        }
    }

    func clearError() {
        chat.clearError()
    }

    func loadOlderMessages() {
        guard let feed, state?.hasOlderMessages == true, loading == nil else { return }
        loading = Task { [weak self] in
            do {
                try await feed.loadOlderMessages()
            } catch {
                if let failure = AgentsError(reporting: error) {
                    self?.chat.failed(nil, failure)
                }
            }
            self?.loading = nil
        }
    }

    func decideTool(_ id: String, allowed: Bool) {
        guard let feed, chat.deciding(id) else { return }
        answer(id) {
            try await feed.decide(id, allowed: allowed)
            return true
        }
    }

    /// Opens the page the agent's reply asks the person to sign in at, which has to be `url`:
    /// anybody in the channel can post a step with a page of their own under a real call's id.
    func connectTool(_ id: String, url: URL) {
        guard chat.decisions[id]?.isSending != true else { return }
        guard let signIn, let page = feed?.signIn(id), page == url else {
            chat.decisionFailed(id)
            return
        }
        _ = chat.deciding(id)
        answer(id) { try await signIn(page) }
    }

    func declineToolAuthorization(_ id: String) {
        guard let feed, chat.deciding(id) else { return }
        answer(id) {
            try await feed.declineLogin(id)
            return true
        }
    }

    func close() async {
        guard !isClosed else { return }
        isClosed = true
        connecting?.cancel()
        sending?.cancel()
        loading?.cancel()
        requests.cancelAll()
        following = []
        watching = nil
        internet = nil
        feed = nil
        await state?.voiceSlot?.close()
        guard let session = state?.session else { return }
        state?.session = nil
        await release(session)
    }

    /// The session, open, on its call, for `voice`: the agent is put on it unless it is there.
    /// A session that could not be opened is opened again first.
    func sessionOnCall() async throws -> AgentSession {
        if state?.session == nil {
            switch state?.connection {
            case .failed, .idle: start()
            default: break
            }
            await connecting?.value
        }
        guard let session = state?.session else {
            if case .failed(let message, let cause, _) = state?.connection {
                throw cause ?? AgentsError.configuration(message)
            }
            throw CancellationError()
        }
        // Hung up while the session opened: the agent is not put on the call.
        try Task.checkCancellation()
        if session.session.callID.isEmpty || !session.isOnCall {
            try await session.startVoice()
        }
        return session
    }

    /// The call was hung up: the agent goes back to writing.
    func callLeft() async {
        guard let session = state?.session, session.isOnCall else { return }
        // A session that ended meanwhile has no call to stop.
        _ = try? await session.stopVoice()
    }

    /// Opens the session, unless one is open with its socket going, and its conversation. Each
    /// `await` can end the attempt: `start()` made another, or `close()` ran.
    private func openSession(_ attempt: Int) async {
        do {
            let session: AgentSession
            if let current = state?.session, current.failure == nil {
                session = current
            } else {
                let made = try await createSession()
                guard !isClosed else {
                    await release(made)
                    return
                }
                guard attempt == self.attempt else {
                    // The session in use stays: `fromSession` makes the same one each time.
                    if made !== state?.session {
                        await made.detach()
                    }
                    return
                }
                let stopped = state?.session
                feed = nil
                following = []
                sessionFailure = nil
                state?.session = made
                session = made
                if let stopped, stopped !== made {
                    // The session whose socket stopped. One the new session carries on, as
                    // `attach` makes, is only detached, so the conversation goes on.
                    if stopped.session.id == made.session.id {
                        await stopped.detach()
                    } else {
                        await release(stopped)
                    }
                    guard attempt == self.attempt, !isClosed else { return }
                }
            }
            if let feed, feed.failure != nil {
                // Its channel stopped following the conversation, so it is opened again.
                self.feed = nil
                following = []
                channelFailure = nil
            }
            if feed == nil {
                let feed = try await MessageFeed(session)
                guard attempt == self.attempt, !isClosed else { return }
                self.feed = feed
                follow(session, feed)
            }
            state?.connection = .ready
            showOffline()
        } catch {
            guard let failure = AgentsError(reporting: error), attempt == self.attempt, !isClosed else { return }
            let offline = isNetworkGone || failure.isOffline
            state?.isOffline = offline
            state?.connection = .failed(
                message: offline ? "You're offline. Check your internet connection and try again." : failure.localizedDescription,
                cause: failure, isOffline: offline)
        }
    }

    private func follow(_ session: AgentSession, _ feed: MessageFeed) {
        feed.observe { [weak self, weak feed] messages, hasOlderMessages in
            self?.received(messages, hasOlderMessages: hasOlderMessages, in: session)
            self?.channel(failed: feed?.failure)
        }
        // Published from the main actor, which is where the session changes. Each comes before
        // the session holds it, so the value handed over is what is read.
        session.$conversation
            .sink { [weak self] conversation in MainActor.assumeIsolated { self?.changed(conversation, in: session) } }
            .store(in: &following)
        session.$failure
            .sink { [weak self] failure in
                MainActor.assumeIsolated {
                    self?.sessionFailure = failure
                    self?.showOffline()
                }
            }
            .store(in: &following)
        session.on(.error) { [weak self] event in
            if MessageFeed.couldNotAnswer(event) {
                self?.chat.couldNotAnswer()
            }
        }
        .store(in: &following)
        session.on(.responding) { [weak self] _ in self?.chat.responding() }
            .store(in: &following)
        // The router took no answer for the call, as for one it no longer waits on, so its card
        // offers to answer again.
        session.on(.toolApprovalIgnored) { [weak self] event in
            self?.chat.forget(event.string("tool_call_id"))
        }
        .store(in: &following)
    }

    /// The conversation's channel stopped following it, as when Stream refused the user's token
    /// for good, or followed it again. Stopped, it shows as the session failing, which `retry()`
    /// opens again; following again, as once another conversation opened the connection again,
    /// it is ready.
    private func channel(failed failure: AgentsError?) {
        guard !isClosed else { return }
        let before = channelFailure
        channelFailure = failure
        if let failure {
            guard before == nil else { return }
            state?.connection = .failed(
                message: failure.localizedDescription, cause: failure, isOffline: failure.isOffline)
        } else if before != nil, case .failed = state?.connection {
            state?.connection = .ready
        }
    }

    private func received(_ messages: [AgentMessage], hasOlderMessages: Bool, in session: AgentSession) {
        let userID = session.backend.user?.id ?? ""
        let onCall = session.isOnCall
        chat.received(
            messages.map {
                AIMessage(
                    $0, userID: userID, agentID: session.session.agentID, startedAt: began,
                    timeout: { session.toolTimeout(for: $0, onCall: onCall) })
            })
        if state?.hasOlderMessages != hasOlderMessages {
            state?.hasOlderMessages = hasOlderMessages
        }
    }

    private func changed(_ conversation: Conversation, in session: AgentSession) {
        chat.changed(conversation.state)
        let calls = ToolCall.latestAnswer(in: conversation, startedAt: &startedAt).map { call in
            var call = call
            call.timeout = session.toolTimeout(for: call.name, onCall: conversation.isOnCall)
            return call
        }
        if state?.activeToolCalls != calls {
            state?.activeToolCalls = calls
        }
    }

    /// When call `id` began: when it was first seen, less how long it had run by then. A call
    /// first seen once it ended has no beginning here.
    private func began(_ id: String, _ status: ToolCallStatus, _ duration: TimeInterval?) -> Date? {
        if let start = startedAt[id] { return start }
        guard !status.isFinished else { return nil }
        let start = Date().addingTimeInterval(-(duration ?? 0))
        startedAt[id] = start
        return start
    }

    private func show() {
        guard let state else { return }
        let messages = chat.messages
        if state.messages != messages {
            state.messages = messages
        }
        let status = chat.status
        if state.status != status {
            state.status = status
        }
    }

    private func showOffline() {
        guard let state else { return }
        var offline = isNetworkGone || sessionFailure?.isOffline == true
        if case .failed(_, _, true) = state.connection {
            offline = true
        }
        if state.isOffline != offline {
            state.isOffline = offline
        }
    }

    /// Asks the last question again, or dismisses the error.
    private func askAgain() {
        guard let attempt = chat.retry() else { return }
        send(attempt)
    }

    /// Sends the person's answer to call `id` with `work`, which says whether it went: one that
    /// did not, such as a sign-in the person backed out of, is forgotten, so they can answer
    /// again. One that went shows on its way until the conversation shows the call carried on.
    private func answer(_ id: String, _ work: @escaping @MainActor () async throws -> Bool) {
        requests.run { [weak self] in
            do {
                if try await !work() {
                    self?.chat.forget(id)
                }
            } catch is CancellationError {
                self?.chat.forget(id)
            } catch {
                self?.chat.decisionFailed(id)
            }
        }
    }

    private func release(_ session: AgentSession) async {
        if closeOnDispose {
            await session.close()
        } else {
            await session.detach()
        }
    }

    /// Only a change to no network counts, as for a session's own socket (`Recovery`): a first
    /// reading of none is not believed, as when a router on this device can still be reached.
    private func network(_ now: InternetConnectionStatus) {
        let was = networkStatus
        networkStatus = now
        if now == .unavailable, was.isAvailable {
            isNetworkGone = true
        } else if now.isAvailable {
            isNetworkGone = false
        }
        showOffline()
    }

    /// Hands the monitor's readings over on the main queue. Nonisolated, so its closure is not
    /// isolated to the main actor: the monitor reports on a queue of its own, where one that is
    /// traps.
    private nonisolated static func watch(_ internet: InternetConnection, for chat: LiveChat) -> AnyCancellable {
        internet.$status
            .receive(on: DispatchQueue.main)
            .sink { [weak chat] status in
                MainActor.assumeIsolated { chat?.network(status) }
            }
    }
}

/// An `AgentSessionState` with no session behind it, for previews: what the person asks shows,
/// and `reply` answers it a word at a time.
@MainActor
@usableFromInline
package final class PreviewChat: Driver {
    /// The conversation a preview shows unless told another.
    @usableFromInline
    package static let messages = [
        AIMessage(id: "u-1", role: .user, text: "How do I show a conversation with an agent in SwiftUI?"),
        AIMessage(
            id: "a-1", role: .assistant,
            text: """
                Keep an `AgentSessionState` in a `@StateObject`:

                ```swift
                @StateObject var state = AgentSessionState.create { try await startSession() }
                ```
                """),
    ]

    /// How a preview answers unless told otherwise.
    @usableFromInline
    package static let reply: @MainActor (String) async throws -> String = { question in
        "Preview reply to \"\(question)\". Add your Stream API key and user token to talk to a live agent."
    }

    fileprivate weak var state: AgentSessionState?

    private let reply: (@MainActor (String) async throws -> String)?
    private let onSend: @MainActor (String) -> Void
    private let onStop: @MainActor () -> Void
    private let onRetry: @MainActor () -> Void
    private var replying: Task<Void, Never>?
    private var lastQuestion: String?

    fileprivate init(
        reply: (@MainActor (String) async throws -> String)?, onSend: @escaping @MainActor (String) -> Void,
        onStop: @escaping @MainActor () -> Void, onRetry: @escaping @MainActor () -> Void
    ) {
        self.reply = reply
        self.onSend = onSend
        self.onStop = onStop
        self.onRetry = onRetry
    }

    fileprivate func send(_ attempt: SessionChat.Attempt) {
        guard let state else { return }
        state.status = .idle
        state.messages.append(
            AIMessage(
                id: "preview-\(state.messages.count + 1)", role: .user, text: attempt.text,
                attachments: attempt.attachments.map { url in
                    MessageFeed.isAudioFile(url)
                        ? MessageAttachment(kind: .audio, url: url, name: url.lastPathComponent, mimeType: "audio/*")
                        : .image(url, name: url.lastPathComponent)
                }))
        onSend(attempt.text)
        answer(attempt.text.isEmpty ? "attachment" : attempt.text)
    }

    fileprivate func open() {
        // A preview has nothing to open.
    }

    fileprivate func interrupt() {
        replying?.cancel()
        replying = nil
        guard let state else { return }
        state.status = .idle
        if let last = state.messages.indices.last, state.messages[last].isGenerating {
            state.messages[last].isGenerating = false
        }
        onStop()
    }

    fileprivate func retry() {
        onRetry()
        state?.status = .idle
        if let lastQuestion {
            answer(lastQuestion)
        }
    }

    fileprivate func clearError() {
        if case .error = state?.status {
            state?.status = .idle
        }
    }

    fileprivate func loadOlderMessages() {}
    fileprivate func decideTool(_ id: String, allowed: Bool) {}
    fileprivate func connectTool(_ id: String, url: URL) {}
    fileprivate func declineToolAuthorization(_ id: String) {}

    fileprivate func sessionOnCall() async throws -> AgentSession {
        throw AgentsError.configuration("a preview has no session to put on a call")
    }

    fileprivate func callLeft() async { /* A preview has no call. */ }

    fileprivate func close() async {
        replying?.cancel()
        replying = nil
    }

    /// Thinks a moment, then writes `reply`'s answer a word at a time.
    private func answer(_ question: String) {
        guard let reply else { return }
        lastQuestion = question
        replying?.cancel()
        replying = Task { [weak self] in
            do {
                self?.state?.status = .thinking()
                try await Task.sleep(nanoseconds: 350_000_000)
                let words = try await reply(question).split(separator: " ")
                guard let state = self?.state else { return }
                let id = "preview-reply-\(state.messages.count + 1)"
                state.messages.append(AIMessage(id: id, role: .assistant, isGenerating: true))
                state.status = .streaming
                for (index, word) in words.enumerated() {
                    try Task.checkCancellation()
                    guard let last = state.messages.indices.last, state.messages[last].id == id else { return }
                    state.messages[last].text += (index == 0 ? "" : " ") + word
                    state.messages[last].isGenerating = index < words.count - 1
                    try await Task.sleep(nanoseconds: 28_000_000)
                }
                state.status = .idle
            } catch is CancellationError {
            } catch {
                self?.state?.status = .error(message: error.localizedDescription, cause: AgentsError(reporting: error))
            }
        }
    }
}

/// Requests made for the person, such as their answer to a tool call: each is forgotten once it
/// is done, and all of them are cancelled when what made them closes.
@MainActor
package final class Requests {
    private var running: [UUID: Task<Void, Never>] = [:]

    package init() { /* Nothing runs yet. */ }

    package func run(_ work: @escaping @MainActor () async -> Void) {
        let key = UUID()
        running[key] = Task { [weak self] in
            await work()
            self?.running[key] = nil
        }
    }

    package func cancelAll() {
        running.values.forEach { $0.cancel() }
        running = [:]
    }
}

extension AgentsError {
    /// Whether the device could not reach the network: a request that never got through for
    /// want of it, or a socket that went without a close.
    package var isOffline: Bool {
        switch self {
        case .transport(let error):
            guard let error = error as? URLError else { return false }
            return [
                .notConnectedToInternet, .networkConnectionLost, .cannotFindHost, .cannotConnectToHost,
                .dnsLookupFailed, .timedOut, .dataNotAllowed, .internationalRoamingOff,
            ].contains(error.code)
        case .socketClosed(let code, _):
            // 0 is a socket this SDK let go, the network gone or nothing heard; 1006 one that went
            // without a close.
            return code == 0 || code == URLSessionWebSocketTask.CloseCode.abnormalClosure.rawValue
        default:
            return false
        }
    }
}
