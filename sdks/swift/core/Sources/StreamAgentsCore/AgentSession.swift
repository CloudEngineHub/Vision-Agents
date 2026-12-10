import Combine
import Foundation
import StreamCore

/// A live conversation, in a shape SwiftUI can bind to: hold it with `@StateObject` or
/// `@ObservedObject`.
///
/// The whole object is on the main actor: it exists to be read by views, and the alternative
/// -- an actor holding the state with a main-actor copy beside it -- means two truths and a
/// window in which they disagree. The concurrency is in the socket, which is an actor of its
/// own, and the read loop below is main-actor isolated, so folding an event into the
/// transcript needs no hop and no lock.
@MainActor
public final class AgentSession: ObservableObject {
    /// The session the router opened, as of the last `update`.
    @Published public private(set) var session: Session

    /// The transcript and what the agent is doing.
    @Published public private(set) var conversation = Conversation()

    /// Whether the router is sending the conversation here: it took the socket, which is still
    /// open.
    @Published public private(set) var isConnected = false

    /// Why the socket stopped, or why it never opened, or nil. A conversation that ended normally
    /// has none.
    @Published public private(set) var failure: AgentsError?

    /// Calls of tools that ask first, waiting for the person to answer with `decide`, oldest
    /// first. A conversation kept in Stream Chat also shows each on its reply's step.
    @Published public private(set) var approvals: [ToolApprovalRequest] = []

    /// What the router holds this session by, which is what addresses it and its socket.
    public var id: String { session.id }

    public var turns: [Turn] { conversation.turns }
    public var state: Conversation.State { conversation.state }
    /// Whether the agent is on the session's call: voice started here or on another device, and
    /// not stopped since. `session.callID` says only what this device last heard from a request.
    public var isOnCall: Bool { conversation.isOnCall }

    /// This session's turns as the router wrote them down: asking, reading back, rewinding.
    ///
    /// What is asked here is shown in `turns` straight away, since a conversation in writing
    /// is never heard back, and taken back if the router refused it or never got it.
    public var responses: Responses {
        Responses(
            backend: backend, sessionID: session.id,
            asked: { [weak self] text in self?.conversation.asked(text) },
            takeBack: { [weak self] id in self?.conversation.takeBack(id) },
            asking: { [weak self] requestID, again in self?.awaiting = (requestID, Date(), again) })
    }

    /// Where the session lives and who is asking, for the chat channel and the call to connect as.
    package let backend: Backend
    private let socket: SessionSocket
    /// The tools whose calls are answered here, by name.
    package private(set) var tools: [String: AgentTool]
    /// How long the router waits for a call of one of `tools` that names no timeout of its own:
    /// the `SessionOptions.toolTimeout` this device opened the session with, or nil.
    private let toolTimeout: TimeInterval?
    /// The tools whose adding or removal was never answered, so the router may or may not offer
    /// them.
    private var unsettledTools: Set<String> = []
    /// Whether a change of tools is under way, and the ones waiting for it (`oneAtATime`).
    private var changingTools = false
    private var waitingToChangeTools: [CheckedContinuation<Void, Never>] = []
    /// The calls answered or run here, each claimed before its answer is sent, so a call
    /// answered twice, by id or as shown, is answered once, and one the router sends again is
    /// not asked about or run again.
    private var answered: Set<String> = []
    /// Calls allowed from the conversation without their arguments, run once the router sends
    /// them.
    private var allowedShown: Set<String> = []
    /// The calls the router cancelled, which an answer must not run.
    private var cancelled: Set<String> = []
    /// The calls of this session's tools running here, by id, which the router cancelling one,
    /// or the session closing, stops.
    private var running: [String: Task<Void, Never>] = [:]
    /// Where following the conversation stands. Each change is one assignment, made before
    /// whatever is awaited next, and an attempt to connect checks it is still the current one
    /// after each of its awaits, since `close()` can run during any of them.
    private var lifecycle: Lifecycle {
        didSet { project() }
    }
    /// Whoever is reading `events()`, each with a stream of their own, or nil once the session
    /// has stopped and there is nothing more to read.
    private var subscribers: [UUID: AsyncThrowingStream<AgentEvent, any Error>.Continuation]? = [:]
    /// What `on(_:perform:)` registered, locked rather than main-actor isolated so a
    /// cancellable released anywhere takes its handler away at once.
    private let handlers = AllocatedUnfairLock<[UUID: (kind: AgentEvent.Kind, handle: @MainActor (AgentEvent) -> Void)]>([:])
    /// The frames this device's camera showed lately, while it is on a call with it on, which
    /// answer the router's `get_video_frames`.
    package var cameraFrames: CameraFrames?
    /// Where the conversation had got to, as the router numbers the frames of a socket that can
    /// be resumed: what one that dropped carries on from.
    private var cursor = ""
    /// The question asked last through `responses`, by the request it was sent as, which a
    /// socket carrying on asks the router about, when, and how to ask it again until it has been.
    private var awaiting: (requestID: String, at: Date, again: (@Sendable () -> CreateResponseRequest)?)?
    /// The question being asked again, which closing waits for before it stops the session: the
    /// router carries an ended conversation on when it is asked something.
    private var askingAgain: Task<Void, Never>?
    /// Results of this session's tools that could not be sent because the socket dropped, sent
    /// once it carries on: the router waits for them whichever socket they come on.
    private var unsent: [Command] = []
    /// How a dropped socket is opened again. Tests shorten the waits and stand in for the
    /// network and the app.
    var reconnection = Reconnection()
    /// The network and the app's state, watched while a text session is followed: what drops its
    /// socket, and holds an attempt to open it again until one could get through.
    private var recovery: Recovery?
    /// The opening of the socket followed, which a drop decided here is meant for.
    private var opening = 0
    /// When the socket followed opened, as uptime: how long it stayed open says whether it was
    /// working.
    private var openedAt: TimeInterval = 0
    /// The waits between attempts to open the socket again, kept from one drop to the next and
    /// started over only after a socket that stayed open `Reconnection.steadyAfter`, so a router
    /// that takes the socket and closes it at once is asked again less and less often.
    private var retries: (any RetryStrategy)?

    /// Where following the conversation stands.
    private enum Lifecycle {
        /// Opened with `watch: false`: nothing here watches it, so there is no socket. Its turns
        /// go in through `responses.create` and are read back from `responses`.
        case unwatched
        /// Not followed yet: never started, or the last attempt never got a socket, which the
        /// error says why. `start()` tries again.
        case waiting(AgentsError?)
        /// Fetching the token and opening the socket. `attempt` tells this attempt's work apart
        /// once it is no longer the current one, and `done` is what a second `start()` waits for.
        case connecting(attempt: UUID, done: Task<Void, Never>)
        /// The router took the socket and sends the conversation here.
        case connected(attempt: UUID, pump: Task<Void, Never>)
        /// The socket dropped without the session ending, and is being opened again after the
        /// last frame read. `retrying` waits between attempts and makes them.
        case reconnecting(attempt: UUID, retrying: Task<Void, Never>)
        /// The socket stopped after it opened and is not opened again, which the error says
        /// why: the session ended, which is no error, the router refused it back, or it was a
        /// call's that the router took down with it on its way down.
        case dropped(AgentsError?)
        /// `close()`, `detach()` or `delete()` ran: nothing here follows the conversation again.
        case closed
    }

    init(backend: Backend, session: Session, tools: [AgentTool], toolTimeout: TimeInterval? = nil, watched: Bool = true) {
        self.session = session
        self.backend = backend
        lifecycle = watched ? .waiting(nil) : .unwatched
        self.tools = Dictionary(tools.map { ($0.name, $0) }, uniquingKeysWith: { first, _ in first })
        self.toolTimeout = toolTimeout
        socket = SessionSocket(
            url: backend.socketURL(
                path: "/v1/agents/sessions/\(session.id)/events",
                // Interim transcripts arrive several times a second and decisions are for
                // somebody watching a call, not for an app holding one.
                query: ["decisions": "false"]),
            headers: [:],
            urlSession: backend.urlSession)
        conversation.isOnCall = !session.callID.isEmpty
        // Opened as whoever the backend acts for now, so that their signing out detaches it.
        backend.identity.opened(self)
    }

    /// Nobody holds the session any more, so nothing else would close its socket, stop its tools
    /// or end its readers' streams. The socket is closed as `detach()` closes it, leaving the
    /// session running for whoever else follows it: what ending it means is the app's to say.
    deinit {
        if case .reconnecting(_, let retrying) = lifecycle {
            retrying.cancel()
        }
        for call in running.values {
            call.cancel()
        }
        subscribers?.values.forEach { $0.finish() }
        Task { [socket] in await socket.close() }
    }

    /// Opens the socket and starts following the conversation, returning once the router is
    /// sending it here, or once it failed, which `failure` says. A session from
    /// `sessions.create` has started already. Doing this while it is started does nothing, and
    /// so does doing it on a session opened with `watch: false`.
    ///
    /// A socket that never opened, such as one the router refused, is tried again. One that
    /// drops once open is opened again by itself, carrying on after the last frame it read,
    /// until the router refuses it back: a call's too, whose audio a dropped socket never
    /// touches, unless the router went down and took the call with it, or the call ended
    /// meanwhile. One whose session ended is not: attach to the session again instead.
    public func start() async {
        switch lifecycle {
        case .unwatched, .connected, .reconnecting, .dropped, .closed:
            return
        case .connecting(_, let done):
            await done.value
        case .waiting:
            let attempt = UUID()
            // Isolated to the main actor as this is, so it runs only once `lifecycle` names it.
            let done = Task { await connect(attempt) }
            lifecycle = .connecting(attempt: attempt, done: done)
            await done.value
        }
    }

    private func connect(_ attempt: UUID) async {
        // A text session outlives its socket, and so does a call, whose audio is Stream Video's:
        // both are opened again after a drop. But a router going down takes a call with it, the
        // agent leaving it, and a watch on the next router would carry the conversation on in
        // writing, so a call's socket the router closes on its way down is the call's end.
        // Decided here once: a text session moved onto a call is still a text one, as its
        // conversation outlives the call.
        let onCall = !session.callID.isEmpty
        // Watched from before the socket opens, so the app going to the background meanwhile
        // is not missed.
        if recovery == nil {
            let reconnection = reconnection
            recovery = Recovery(network: reconnection.network(), app: reconnection.app()) { [weak self] reason, inBackground in
                self?.lost(reason, inBackground: inBackground)
            }
        }
        let headers: [String: String]
        do {
            headers = try await backend.headers()
        } catch {
            return failed(attempt, error)
        }
        // Closed while the token was fetched: nothing is opened.
        guard isCurrent(attempt) else { return }
        let stream = await socket.open(headers: headers, query: Self.resuming)
        let opened = await socket.isOpen
        let opening = await socket.openings
        guard isCurrent(attempt) else { return await socket.close() }
        guard opened else {
            // A refused upgrade ends the stream at once, with what the router answered.
            do {
                for try await _ in stream {}
                failed(attempt, AgentsError.socketClosed(code: 0, reason: "the socket did not open"))
            } catch {
                failed(attempt, error)
            }
            return
        }
        lifecycle = .connected(
            attempt: attempt, pump: follow(stream, attempt, onCall: onCall, reconnected: false))
        self.opening = opening
        openedAt = ProcessInfo.processInfo.systemUptime
        letGoIfAway()
    }

    /// How many events a reader of `events()` may fall behind before it is told so.
    static let eventsHeld = 256

    /// What every socket asks for: to be resumable, and the router's healthchecks, without which
    /// a connection that went away without a close is never read as gone.
    private static let resuming = [
        URLQueryItem(name: "resumable", value: "true"), URLQueryItem(name: "healthcheck", value: "true"),
    ]

    /// The code the router closes a resumable socket with when it goes down.
    private static let routerRestarting = 1012

    /// The socket can carry nothing more, as `Recovery` says, so it is let go, and opened again
    /// once it can be. A session on a call keeps it through the app's time in the background:
    /// the call keeps the app running, and its tools are still called.
    private func lost(_ reason: String, inBackground: Bool) {
        guard case .connected = lifecycle, !(inBackground && !session.callID.isEmpty) else { return }
        let opening = opening
        Task { [socket] in await socket.drop(opening, because: reason) }
    }

    /// A socket that opened while the app was in the background with no time left would be held
    /// open through the suspension, as the app went while it was opening: it is let go at once,
    /// and opened again when the app comes back.
    private func letGoIfAway() {
        guard let recovery, recovery.isAway, !recovery.hasTime else { return }
        lost("the app is in the background", inBackground: true)
    }

    /// Whether an attempt to open the socket again could get through: not with the network gone,
    /// nor in the background, where iOS is about to suspend the app, unless a call keeps it
    /// running.
    private var mayTry: Bool {
        guard let recovery else { return true }
        return !recovery.isOffline && (!recovery.isAway || !session.callID.isEmpty)
    }

    /// Reads `attempt`'s socket until it ends, keeping `cursor` at its last frame, and opens it
    /// again after it if it drops without the session ending: a call's not once the router closes
    /// it on its way down, which took the call with it. The `resumed` a first socket starts with
    /// only says where its frames start, so it is not handed on; a reconnected one's says what the
    /// socket missed.
    private func follow(
        _ stream: AsyncThrowingStream<AgentEvent, any Error>, _ attempt: UUID, onCall: Bool, reconnected: Bool
    ) -> Task<Void, Never> {
        Task { [weak self] in
            do {
                for try await event in stream {
                    // Weakly, so that a session nobody holds any more stops rather than
                    // keeping itself alive through its own read loop, and only while this
                    // attempt is the current one, so nothing is answered once it is closed.
                    guard let self, self.isCurrent(attempt) else { return }
                    // A reconnected socket's `resumed` names the newest frame, and the ones the
                    // socket missed follow it: its cursor is taken only when they are not coming,
                    // so a drop before they are read asks for them again.
                    let at = event.string("cursor")
                    if !at.isEmpty, event.kind != .resumed || !reconnected || event["complete"].boolValue == false {
                        self.cursor = at
                    }
                    guard event.kind != .resumed || reconnected else { continue }
                    self.apply(event)
                    if event.kind == .resumed {
                        // Before the frames after it, which answer the question if it is asked.
                        await self.askAgain(after: event)
                    }
                }
                // The router closed it normally, which is how it says the session ended.
                self?.stopped(attempt, nil)
            } catch AgentsError.socketClosed(let code, _) where !(onCall && code == Self.routerRestarting) {
                self?.reconnect(attempt, onCall: onCall)
            } catch {
                self?.stopped(attempt, error)
            }
        }
    }

    /// The socket of `attempt` dropped without the session ending: it is opened again after the
    /// last frame read until it opens, the router refuses it for good, or the session is closed
    /// or detached. The first attempt is at once and the waits between the rest grow, as
    /// StreamCore's `DefaultRetryStrategy` has Stream Chat's and Video's grow, cut short when the
    /// network or the app comes back. No attempt is made while the network is gone or the app is
    /// in the background: the first after either comes back is at once. Meanwhile nothing is let
    /// go: readers of `events()` keep reading, calls waiting for the person keep waiting, and
    /// tools running keep running, what they return sent once the socket is back.
    private func reconnect(_ dropped: UUID, onCall: Bool) {
        guard isCurrent(dropped) else { return }
        // A socket that stayed open a while was working, so this reconnect starts over from no
        // failures, at once. One dropped soon after it opened is one more failure.
        if retries == nil {
            retries = reconnection.retries()
        }
        if ProcessInfo.processInfo.systemUptime - openedAt >= reconnection.steadyAfter {
            retries?.resetConsecutiveFailures()
        }
        let attempt = UUID()
        let recovery = recovery
        // Isolated to the main actor as this is, so it runs only once `lifecycle` names it.
        let retrying = Task { [weak self] in
            var renewed = false
            while !Task.isCancelled {
                await recovery?.pause(self?.retries?.getDelayAfterTheFailure() ?? 0)
                while !Task.isCancelled, self?.mayTry == false {
                    await recovery?.pause(nil)
                }
                // Weakly between attempts, so a session nobody holds any more stops trying.
                guard let self, self.isCurrent(attempt) else { return }
                if await self.reopen(attempt, onCall: onCall, renewed: &renewed) { return }
            }
        }
        lifecycle = .reconnecting(attempt: attempt, retrying: retrying)
    }

    /// One attempt at opening the socket of `attempt` again, after the last frame read and
    /// asking after the question waited on, saying whether reconnecting is over: it opened, the
    /// router refused it for good, which stops following the conversation, or the session was
    /// closed. A refusal of a token that expired is tried once more with a fresh one, and a
    /// rate limit, a 5xx or no answer at all are tried again after a wait.
    private func reopen(_ attempt: UUID, onCall: Bool, renewed: inout Bool) async -> Bool {
        if onCall {
            // A call that ended while its socket was away, as when the agent left it, is followed
            // no further: a watch would carry the conversation on in writing.
            let now: Session
            do {
                now = try await StreamAgents(backend: backend).sessions.get(session.id)
            } catch AgentsError.http(let failure) where (400..<500).contains(failure.status) && failure.status != 429 {
                // Who is asking or what the session is, which the router would say again.
                if isCurrent(attempt) { stopped(attempt, AgentsError.http(failure)) }
                return true
            } catch AgentsError.configuration(let problem) {
                // Nobody to act for any more, as after signing out: no attempt would get through.
                if isCurrent(attempt) { stopped(attempt, AgentsError.configuration(problem)) }
                return true
            } catch {
                return !isCurrent(attempt)
            }
            guard isCurrent(attempt) else { return true }
            guard now.state != .ended else {
                stopped(attempt, nil)
                return true
            }
        }
        // Read before the token is, so a refusal is renewed only for whoever it was refused for.
        let sentFor = backend.identity.user?.id
        let headers: [String: String]
        do {
            headers = try await backend.headers()
        } catch AgentsError.configuration(let problem) {
            // Nobody to act for any more: no attempt would get through.
            stopped(attempt, AgentsError.configuration(problem))
            return true
        } catch {
            // The app could not give a token, such as with no network: tried again.
            return !isCurrent(attempt)
        }
        guard isCurrent(attempt) else { return true }
        var query = Self.resuming
        if !cursor.isEmpty {
            query.append(URLQueryItem(name: "cursor", value: cursor))
        }
        if let awaiting {
            query.append(URLQueryItem(name: "request_id", value: awaiting.requestID))
        }
        let stream = await socket.open(headers: headers, query: query)
        let opened = await socket.isOpen
        let opening = await socket.openings
        guard isCurrent(attempt) else {
            await socket.close()
            return true
        }
        if opened {
            lifecycle = .connected(
                attempt: attempt, pump: follow(stream, attempt, onCall: onCall, reconnected: true))
            self.opening = opening
            openedAt = ProcessInfo.processInfo.systemUptime
            letGoIfAway()
            let results = unsent
            unsent = []
            for result in results {
                await deliver(result)
            }
            return true
        }
        // A refused upgrade ends the stream at once, with what the router answered.
        var refusal: (any Error)?
        do {
            for try await _ in stream {}
        } catch {
            refusal = error
        }
        guard case AgentsError.http(let failure)? = refusal, (400..<500).contains(failure.status),
            failure.status != 429
        else { return false }
        if failure.status == 401, !renewed, backend.expireToken(headers, sentFor: sentFor) {
            renewed = true
            return false
        }
        // Who is asking or what the session is, which the router would say again.
        stopped(attempt, refusal)
        return true
    }

    /// Asks the question waited on once more when the router says it stopped answering it on
    /// its way down, which it never answers again, under a request of its own. Asked once: one
    /// interrupted again is left as the router left it, and so is one asked too long ago to be
    /// waited on still. `turns` does not show it again; a conversation kept in Stream Chat shows
    /// the person's message once more, as the router writes one for each request.
    private func askAgain(after resumed: AgentEvent) async {
        let receipt = resumed["command"].dictionaryValue ?? [:]
        guard resumed["complete"].boolValue == false, receipt["state"]?.stringValue == "interrupted",
            let awaiting, receipt["request_id"]?.stringValue == awaiting.requestID, let again = awaiting.again,
            Date().timeIntervalSince(awaiting.at) < reconnection.askAgainWithin
        else { return }
        let body = again()
        self.awaiting = body.requestId.map { ($0, Date(), nil) }
        let id = session.id
        let backend = backend
        let asking = Task {
            // Asked on nobody's behalf, so nobody to throw to: if it fails, the reply stays as the
            // router left it, interrupted, which the transcript shows.
            _ = try? await backend.call { @Sendable in try await $0.createResponse(id: id, createResponseRequest: body) }
        }
        askingAgain = asking
        await asking.value
        askingAgain = nil
    }

    /// Every event as it arrives, for a caller building on more than `conversation` holds:
    /// latency timings, tool events, a frame the router added after this SDK shipped.
    ///
    /// Each call is a stream of its own from that moment on; nothing is replayed. It ends when
    /// the session does. A reader that falls 256 events behind reads the ones it holds, in order,
    /// and then throws `AgentsError.fellBehind`, rather than going on with a hole in it or ending
    /// as though the session had: the session goes on, and `events()` again reads what comes
    /// next. Tool calls are answered whether or not anybody reads this.
    public func events() -> AsyncThrowingStream<AgentEvent, any Error> {
        // The oldest are kept, so what a reader that fell behind holds has no hole in it.
        let (stream, continuation) = AsyncThrowingStream.makeStream(
            of: AgentEvent.self, throwing: (any Error).self, bufferingPolicy: .bufferingOldest(Self.eventsHeld))
        if subscribers == nil {
            continuation.finish()
        } else {
            subscribers?[UUID()] = continuation
        }
        return stream
    }

    /// Calls `handler` with every event of `kind`, such as `.toolCallFinished`, until the
    /// returned value is cancelled or released. It needs no loop over `events()`.
    public func on(_ kind: AgentEvent.Kind, perform handler: @escaping @MainActor (AgentEvent) -> Void) -> AnyCancellable {
        let id = UUID()
        handlers.withLock { $0[id] = (kind, handler) }
        return AnyCancellable { [handlers] in handlers.withLock { $0[id] = nil } }
    }

    /// Speaks this without going through the model. `interrupt` stops what the agent is saying
    /// first, rather than waiting for it to finish.
    public func say(_ text: String, interrupt: Bool = false) async throws {
        let socket = try held()
        if interrupt {
            try await socket.send(.interrupt())
        }
        try await socket.send(.say(text))
    }

    /// Abandons the reply in flight, or with `requestID` only the one answering that request,
    /// wherever it got to. An event's `request_id` names it.
    public func interrupt(requestID: String = "") async throws {
        try await held().send(.interrupt(requestID: requestID))
    }

    /// Has the agent join the session's call, `agent:<session id>`, and carry the conversation
    /// on there. Starting voice that is already on does nothing.
    @discardableResult
    public func startVoice() async throws -> Session {
        let reports = conversation.onCallReports
        return took(try await StreamAgents(backend: backend).sessions.startVoice(session.id), askedAfter: reports)
    }

    /// Takes the agent off the call and carries the conversation on in writing. Stopping voice
    /// that is off does nothing.
    @discardableResult
    public func stopVoice() async throws -> Session {
        let reports = conversation.onCallReports
        return took(try await StreamAgents(backend: backend).sessions.stopVoice(session.id), askedAfter: reports)
    }

    /// Renames, relabels, pins or unpins this conversation. Nil leaves a field as it is,
    /// `custom` replaces the labels whole, and `pinned` true pins it and false unpins.
    @discardableResult
    public func update(
        title: String? = nil, description: String? = nil, custom: [String: RawJSON]? = nil,
        pinned: Bool? = nil
    ) async throws -> Session {
        let reports = conversation.onCallReports
        return took(
            try await StreamAgents(backend: backend).sessions.update(
                session.id, title: title, description: description, custom: custom, pinned: pinned),
            askedAfter: reports)
    }

    /// Holds `answer`, the session as the router answered a request sent when the socket had
    /// said `reports` times whether the agent is on the call, and what it says of the call,
    /// unless a `joined` read since says so more lately.
    private func took(_ answer: Session, askedAfter reports: Int) -> Session {
        session = answer
        let onCall = conversation.isOnCall(answering: answer.callID, askedAfter: reports)
        if conversation.isOnCall != onCall {
            conversation.isOnCall = onCall
        }
        return answer
    }

    /// Pins this conversation, which `SessionSort.pinned` lists first. `session.pinnedAt` then
    /// says when.
    @discardableResult
    public func pin() async throws -> Session {
        try await update(pinned: true)
    }

    /// Unpins this conversation.
    @discardableResult
    public func unpin() async throws -> Session {
        try await update(pinned: false)
    }

    /// Continues this conversation as a new session held in writing, leaving this one as it
    /// was. Follow the fork with `sessions.attach(_:)`.
    public func fork(_ options: ForkOptions = ForkOptions()) async throws -> Session {
        try await StreamAgents(backend: backend).sessions.fork(session.id, options)
    }

    /// Gives the agent more of your tools while the conversation runs, such as the ones a card
    /// shown in it brings. Their calls are answered here, as those of the tools the session was
    /// opened with are.
    ///
    /// The router waits for the reply in progress, and every call it made, to finish, and the
    /// model is offered the tools from the next turn. So do not wait for this from inside one of
    /// this session's tools: it waits for that call. A tool named as one this session already
    /// has is refused: to change one, `remove(toolNamed:)` it first, so that no call of it runs
    /// half under each. Only a session this device opened takes tools from it, and a name the
    /// agent has of its own, such as a connector's tool, is refused. A refusal is a 4xx, and takes
    /// the tools back; after any other failure they stay answered, since the router may have
    /// added them, until the next add or remove of the name settles it.
    public func add(tools: [AgentTool]) async throws {
        // A conversation nothing is watching has nowhere to be asked for a call.
        _ = try held()
        guard !tools.isEmpty else { return }
        try await oneAtATime {
            // A name whose adding or removal was never answered may or may not be the router's:
            // it is withdrawn first, so the router and this session agree on which tool it is.
            for tool in tools where unsettledTools.contains(tool.name) {
                try await withdraw(tool.name)
            }
            // Answered from before the router says they are added: the next turn can call one
            // while that answer is still on its way here. A name already answered here keeps
            // its handler, since the router refuses to add it again.
            let added = tools.filter { self.tools[$0.name] == nil }
            for tool in added {
                self.tools[tool.name] = tool
            }
            let id = session.id
            let body = AddSessionToolsRequest(tools: tools.map(\.schema))
            do {
                try await backend.call { @Sendable in try await $0.addSessionTools(id: id, addSessionToolsRequest: body) }
            } catch AgentsError.http(let failure) where (400..<500).contains(failure.status) {
                // Refused, so the router offers none of them.
                for tool in added {
                    self.tools[tool.name] = nil
                }
                throw AgentsError.http(failure)
            } catch {
                // Whether the router offers them is unknown, since a gateway in front of it can
                // answer a 5xx after it added them, so they stay answered until a later add or
                // remove of the name settles it.
                unsettledTools.formUnion(added.map(\.name))
                throw error
            }
        }
    }

    /// Withdraws one of your tools. The router waits for the reply in progress, and every call it
    /// made, to finish, as `add(tools:)` does, so once this returns no call of the tool can still
    /// arrive, and its handler goes. If neither a success nor a 4xx comes back, the handler stays,
    /// since the router may still offer the tool, until the next remove or add of the name
    /// settles it.
    public func remove(toolNamed name: String) async throws {
        try await oneAtATime { try await withdraw(name) }
    }

    /// Withdraws a tool and drops its handler once the router has. A name whose adding or removal
    /// was never answered is settled by the router having none by it as well as by withdrawing it.
    private func withdraw(_ name: String) async throws {
        let id = session.id
        do {
            try await backend.call { @Sendable in try await $0.removeSessionTool(id: id, name: name) }
        } catch AgentsError.http(let failure) where failure.status == 404 && unsettledTools.contains(name) {
        } catch AgentsError.http(let failure) where (400..<500).contains(failure.status) {
            // Refused, so the router offers the tool as it did.
            throw AgentsError.http(failure)
        } catch {
            // Whether the router still offers it is unknown, since a gateway in front of it can
            // answer a 5xx after it withdrew it, so it stays answered until a later add or remove
            // of the name settles it.
            unsettledTools.insert(name)
            throw error
        }
        tools[name] = nil
        unsettledTools.remove(name)
    }

    /// How long the router waits for a call of tool `name` before it fails it, when this device
    /// knows: the tool's own `AgentTool.timeout`, or else the session's `toolTimeout`. Nil for a
    /// tool that is not answered here, whose timeout is the router's to know, and `onCall`, where
    /// the router asks out loud first and the timeout starts only once the person said yes.
    func toolTimeout(for name: String, onCall: Bool) -> TimeInterval? {
        guard !onCall, let tool = tools[name] else { return nil }
        if let own = tool.timeout, own > 0 { return own }
        guard let toolTimeout, toolTimeout > 0 else { return nil }
        return toolTimeout
    }

    /// Answers a call waiting in `approvals`.
    ///
    /// Allowed, the tool runs and its result goes back as it would have. Declined, it never
    /// runs: the model is told the person declined, and the call's step shows `summary`. A
    /// call that is not waiting is left alone, so answering twice does nothing; one the
    /// conversation shows waiting that this session was never asked is answered with a
    /// `ShownToolCall`. If the answer cannot be sent, the call waits again, unless the router
    /// cancelled it meanwhile or the session closed or ended. Closing or detaching the session
    /// while the answer is being sent can cut it off. Then this throws `AgentsError.transport`,
    /// or `AgentsError.socketClosed` if the close reached the socket first, and the call does
    /// not run.
    public func decide(_ toolCallID: String, allowed: Bool, summary: String = "") async throws {
        _ = try await decideHeld(toolCallID, allowed: allowed, summary: summary, on: try held())
    }

    /// Answers a call the conversation shows waiting for the person, such as an approval card
    /// restored from the channel after the session was carried on or the app restarted, which
    /// this session's socket was never asked. A call waiting in `approvals` is answered as
    /// `decide` by id answers it.
    ///
    /// The router settles a client call only with its result, so a declined one is told the
    /// person declined, and an allowed one of this session's tools runs here. One whose
    /// arguments the conversation left out runs when the router sends the call, which it does
    /// to a session that attaches while the call waits. An allowed call of a tool this session
    /// lacks, such as a connector's or the agent's own, is left to whoever has it. A call
    /// answered or run here before is left alone, so answering twice does nothing, and so is one
    /// the router cancelled; one answered here is neither asked about nor run again when the
    /// router sends it. Answer only a call whose step is `awaiting_approval`: the router ignores
    /// an answer to one that is not, but an allowed one would still run here. If the answer
    /// cannot be sent, it can be answered again. Closing or detaching the session while the
    /// answer is being sent can cut it off. Then this throws `AgentsError.transport`, or
    /// `AgentsError.socketClosed` if the close reached the socket first. A tool of this session
    /// does not run. A call the router runs, such as a connector's, may run if the answer reached
    /// the router.
    ///
    /// Only the agent's own reply asks for a tool, as the router reads a turn of the agent's: a
    /// call shown on a message somebody else wrote, whose arguments they chose, is refused with
    /// `AgentsError.configuration`, and so is one that waits for another person than the user
    /// `Backend.setUser` named.
    public func decide(_ call: ShownToolCall, allowed: Bool, summary: String = "") async throws {
        let socket = try held()
        guard call.writtenBy == session.agentID else {
            throw AgentsError.configuration(
                "tool call \(call.id) is shown on a message \(call.writtenBy) wrote, not on the agent's reply: "
                    + "only the agent asks for a tool")
        }
        let userID = backend.user?.id ?? ""
        guard call.targetUserID.isEmpty || call.targetUserID == userID else {
            throw AgentsError.configuration(
                "tool call \(call.id) waits for \(call.targetUserID), whose it is to answer, not \(userID.isEmpty ? "a user not set" : userID)")
        }
        guard !cancelled.contains(call.id), !answered.contains(call.id) else { return }
        if try await decideHeld(call.id, allowed: allowed, summary: summary, on: socket) { return }
        answered.insert(call.id)
        do {
            try await socket.send(
                .toolApproval(
                    id: call.id, allowed: allowed, summary: summary, requestID: call.requestID,
                    turnID: call.turnID))
        } catch {
            answered.remove(call.id)
            throw error
        }
        // Cancelled while the answer was on its way: the router has answered it itself.
        guard !cancelled.contains(call.id) else { return }
        guard allowed else {
            return await deliver(
                .toolResult(
                    id: call.id, output: nil, error: "The person declined this call.",
                    requestID: call.requestID, turnID: call.turnID))
        }
        guard let tool = tools[call.name] else { return }
        if let arguments = call.arguments {
            run(
                AgentEvent.ToolCall(
                    id: call.id, name: call.name, arguments: arguments, requestID: call.requestID,
                    turnID: call.turnID),
                with: tool)
        } else {
            allowedShown.insert(call.id)
        }
    }

    /// Answers the call if it is waiting in `approvals`, and says whether it was. It is claimed
    /// in `answered` before the answer is sent; if the answer cannot be sent, the claim is let go
    /// and the call waits again, unless the router cancelled it meanwhile or the session closed or
    /// ended.
    private func decideHeld(
        _ toolCallID: String, allowed: Bool, summary: String, on socket: SessionSocket
    ) async throws -> Bool {
        guard let index = approvals.firstIndex(where: { $0.id == toolCallID }) else { return false }
        let request = approvals.remove(at: index)
        let call = request.call
        answered.insert(call.id)
        do {
            try await socket.send(
                .toolApproval(
                    id: call.id, allowed: allowed, summary: summary, requestID: call.requestID,
                    turnID: call.turnID))
        } catch {
            answered.remove(call.id)
            // Do not put the call back once the session closed or ended: that emptied `approvals`,
            // and a call put back there could never be answered.
            if !cancelled.contains(call.id), isFollowing {
                approvals.insert(request, at: min(index, approvals.count))
            }
            throw error
        }
        // Cancelled while the answer was on its way: the router has answered it itself.
        guard !cancelled.contains(call.id) else { return true }
        if allowed {
            run(call, with: request.tool)
        } else {
            await deliver(
                .toolResult(
                    id: call.id, output: nil, error: "The person declined this call.",
                    requestID: call.requestID, turnID: call.turnID))
        }
        return true
    }

    /// Declines the sign-in that a call of one of the agent's connectors waits for, whose step in
    /// the conversation is `awaiting_authorization`. The router answers the call itself, so it
    /// runs nothing and the agent is told the person did not connect. A call that is not waiting
    /// is left alone.
    public func declineLogin(_ toolCallID: String) async throws {
        try await held().send(.toolApproval(id: toolCallID, allowed: false))
    }

    /// Ends the session and closes the socket, whatever the socket is doing: the session is
    /// stopped over the socket while the router sends the conversation here, and over HTTP
    /// when nothing it reads is open, such as before `start()`, while it starts, or once the
    /// socket stopped. What it recorded and remembered is kept.
    public func close() async {
        await finish(stopping: true)
    }

    /// Stops following the conversation and closes the socket, leaving the session running for
    /// whoever else follows it, such as a call's screen following a conversation a chat holds.
    /// Calls of this session's tools still running are stopped, as nothing could answer them.
    /// Nothing here follows it again; attach to it again to.
    public func detach() async {
        await finish(stopping: false)
    }

    /// Deletes this conversation: it is stopped, and its turns and what it remembered go with
    /// it.
    public func delete() async throws {
        try await StreamAgents(backend: backend).sessions.delete(session.id)
        // Deleting it stopped it.
        await finish(stopping: false)
    }

    /// Stops following the conversation, and with `stopping` stops the session too. It is closed
    /// before anything is awaited, so an attempt still connecting opens nothing, and that
    /// attempt is over before the session is stopped over HTTP: the router carries an ended
    /// conversation on when it is watched again.
    private func finish(stopping: Bool) async {
        let was = lifecycle
        if case .closed = was { return }
        lifecycle = .closed
        recovery?.stop()
        recovery = nil
        approvals = []
        unsent = []
        // Asked before the session is stopped, so the router does not carry it on after. Detached
        // or deleted, nothing is stopped here, so nothing waits for it.
        if stopping {
            await askingAgain?.value
        }
        conversation.state = .ended
        finishSubscribers()
        for call in running.values {
            call.cancel()
        }
        running = [:]
        var told = false
        if stopping, case .connected = was {
            told = (try? await socket.send(.close)) != nil
        }
        await socket.close()
        switch was {
        case .connecting(_, let done):
            done.cancel()
            // Over before the session is stopped; with nothing to stop, not waited for.
            if stopping { await done.value }
        case .connected(_, let pump):
            pump.cancel()
        case .reconnecting(_, let retrying):
            retrying.cancel()
            // Over before the session is stopped, as for an attempt still connecting.
            if stopping { await retrying.value }
        default:
            break
        }
        if stopping, !told {
            // Nothing the router reads from here is open, so only a request reaches it.
            try? await StreamAgents(backend: backend).sessions.close(session.id)
        }
    }

    /// The socket, or what to do instead of it. Everything sent through it is a message to a
    /// conversation being watched, and one opened with `watch: false` is watched by nothing.
    private func held() throws -> SessionSocket {
        if case .unwatched = lifecycle {
            throw AgentsError.configuration(
                "this conversation is not being watched, so there is nothing to send to: open it "
                    + "without watch: false, or use responses.create and read the turn back through "
                    + "responses.items")
        }
        return socket
    }

    /// Runs one change of tools at a time, in the order they were asked for. A handler is
    /// put in place before the router is asked and taken back when it refuses, so two changes
    /// interleaved across their requests could take back what the other put in place.
    private func oneAtATime(_ change: () async throws -> Void) async throws {
        if changingTools {
            await withCheckedContinuation { waitingToChangeTools.append($0) }
        } else {
            changingTools = true
        }
        defer {
            if waitingToChangeTools.isEmpty {
                changingTools = false
            } else {
                waitingToChangeTools.removeFirst().resume()
            }
        }
        try await change()
    }

    /// Whether `attempt` is the one connecting, connected or reconnecting.
    private func isCurrent(_ attempt: UUID) -> Bool {
        switch lifecycle {
        case .connecting(let current, _), .connected(let current, _), .reconnecting(let current, _):
            current == attempt
        default: false
        }
    }

    /// Whether the conversation is followed here: its socket is open, or being opened again.
    private var isFollowing: Bool {
        switch lifecycle {
        case .connected, .reconnecting: true
        default: false
        }
    }

    /// Sends a call's result. Not sent because the socket dropped, it is kept for the socket that
    /// carries on, if one does: the router waits for it.
    private func deliver(_ result: Command) async {
        do {
            try await socket.send(result)
        } catch {
            if isFollowing {
                unsent.append(result)
            }
        }
    }

    /// `attempt` never got a socket, so nothing was followed and `start()` can try again.
    private func failed(_ attempt: UUID, _ error: (any Error)?) {
        guard isCurrent(attempt) else { return }
        lifecycle = .waiting(AgentsError(reporting: error))
        recovery?.stop()
        recovery = nil
    }

    /// The socket of `attempt` stopped: the conversation is no longer followed here.
    private func stopped(_ attempt: UUID, _ error: (any Error)?) {
        guard isCurrent(attempt) else { return }
        lifecycle = .dropped(AgentsError(reporting: error))
        recovery?.stop()
        recovery = nil
        // Nothing could send what they return, so they are stopped, as detaching stops them.
        for call in running.values {
            call.cancel()
        }
        running = [:]
        approvals = []
        unsent = []
        conversation.state = .ended
        finishSubscribers()
    }

    /// Says what `lifecycle` means for the two that views read.
    private func project() {
        let connected = if case .connected = lifecycle { true } else { false }
        if isConnected != connected {
            isConnected = connected
        }
        switch lifecycle {
        case .waiting(let error), .dropped(let error):
            failure = error
        case .connecting where failure != nil:
            failure = nil
        default:
            break
        }
    }


    private func finishSubscribers() {
        subscribers?.values.forEach { $0.finish() }
        subscribers = nil
    }

    private func apply(_ event: AgentEvent) {
        if event.kind == .resumed, event["complete"].boolValue == false {
            // The router may have restarted, and then has none of the calls these ask about:
            // allowing one would run it for nothing. The ones it still waits on it asks about
            // again after this, and they wait here again.
            approvals = []
        }
        conversation.apply(event)
        for handler in handlers.withLock({ $0.values.filter { $0.kind == event.kind }.map(\.handle) }) {
            handler(event)
        }
        for (id, continuation) in subscribers ?? [:] {
            switch continuation.yield(event) {
            case .enqueued:
                break
            case .dropped:
                // Fallen behind: it reads what it holds, then is told so, where going on would
                // leave a silent hole and finishing would read as the session ending.
                continuation.finish(throwing: AgentsError.fellBehind(events: Self.eventsHeld))
                subscribers?[id] = nil
            default:
                // Terminated: the reader stopped reading.
                subscribers?[id] = nil
            }
        }
        if let call = event.toolCall {
            answer(call)
        } else if event.kind == .toolCancel {
            let id = event.string("id")
            cancelled.insert(id)
            approvals.removeAll { $0.id == id }
            running.removeValue(forKey: id)?.cancel()
        }
    }

    /// Runs a tool the model asked for, or holds the call for the person when the tool asks
    /// first.
    private func answer(_ call: AgentEvent.ToolCall) {
        // Session events are broadcast to observers as well as tool owners. A Python
        // video worker may own this request; an observer must not resolve it first.
        guard call.run else { return }
        if call.name == CameraFrames.toolName, let cameraFrames {
            return show(cameraFrames, for: call)
        }
        guard let tool = tools[call.name] else { return }
        // Allowed from the conversation before its arguments were known: this is the call that
        // answer was waiting for.
        let allowed = allowedShown.remove(call.id) != nil
        // A call this session already answered, ran or is asking about, sent again, as the
        // router does to a socket that attaches while it waits. Asking again would put a settled
        // question back in front of the person, and running it again would do what it does twice.
        if !allowed, answered.contains(call.id) || approvals.contains(where: { $0.id == call.id }) {
            return
        }
        if let approval = tool.approval, !call.approved, !allowed {
            approvals.append(ToolApprovalRequest(call: call, approval: approval, tool: tool))
        } else {
            run(call, with: tool)
        }
    }

    /// Answers the router's request for frames with the ones the camera showed at the moment it
    /// names: what the frames are, then the frames, oldest first. Nothing recent enough is said
    /// as the answer rather than as a failure, as the router's own video workers say it, so the
    /// agent can ask the person to show it again.
    private func show(_ frames: CameraFrames, for call: AgentEvent.ToolCall) {
        let arguments = call.argumentValues
        let at = Date(timeIntervalSince1970: (arguments["at_ms"]?.numberValue ?? Date().timeIntervalSince1970 * 1000) / 1000)
        // Written by a model, so a number past what an Int holds is read as none, not converted.
        let limit = arguments["limit"]?.numberValue.flatMap { Int(exactly: $0.rounded(.towardZero)) } ?? 1
        let answer: Command
        do {
            let selected = try frames.select(at: at, limit: limit)
            let described = selected.map { frame in
                ["frame_id": "camera-\(frame.id)", "captured_at_ms": Int(frame.capturedAt.timeIntervalSince1970 * 1000)] as [String: Any]
            }
            let words = (try? JSONSerialization.data(
                withJSONObject: ["source": "camera", "clock": "device_unix_ms", "frames": described],
                options: [.sortedKeys])).map { String(decoding: $0, as: UTF8.self) } ?? ""
            answer = .toolResult(
                id: call.id, output: words, error: nil,
                images: selected.map { ImageSource(url: "data:image/jpeg;base64," + $0.jpeg.base64EncodedString()) },
                requestID: call.requestID, turnID: call.turnID)
        } catch {
            answer = .toolResult(
                id: call.id, output: error.localizedDescription, error: nil, requestID: call.requestID,
                turnID: call.turnID)
        }
        Task { [weak self] in await self?.deliver(answer) }
    }

    /// Runs a tool and sends back what it returned.
    ///
    /// A task of its own, so a slow tool does not hold up the transcript. The handler is a
    /// nonisolated async closure, so its body does not run on the main actor even though this
    /// call site is on it. A typed tool decodes its type from the arguments as written: turning
    /// the dictionary back into JSON there recurses as deep as the model nested it, on a
    /// smaller stack than the main thread's.
    private func run(_ call: AgentEvent.ToolCall, with tool: AgentTool) {
        // Answered by this session from here on, also once it has finished: the same call sent
        // again afterwards is not run again.
        answered.insert(call.id)
        // Cancelled while the person's answer to it was on its way.
        guard !cancelled.contains(call.id) else { return }
        // Allowed as the session closed: nothing could answer it, nor stop it.
        guard isFollowing else { return }
        running[call.id] = Task { [weak self] in
            defer { self?.running[call.id] = nil }
            do {
                let output: ToolOutput
                if let runWritten = tool.runWritten {
                    output = try await runWritten(call.arguments)
                } else {
                    output = try await tool.run(call.argumentValues)
                }
                // Cancelled, the router no longer waits for it, or the session closed.
                guard !Task.isCancelled else { return }
                await self?.deliver(
                    .toolResult(
                        id: call.id, output: output.text, error: nil, images: output.images,
                        requestID: call.requestID, turnID: call.turnID))
            } catch {
                guard !Task.isCancelled else { return }
                await self?.deliver(
                    .toolResult(
                        id: call.id, output: nil, error: error.localizedDescription,
                        requestID: call.requestID, turnID: call.turnID))
            }
        }
    }
}

/// A tool call as the conversation shows it waiting for the person: the call's step on the
/// reply, and the request and turn the reply was written for (its `support_runtime`), for
/// `AgentSession.decide(_:allowed:summary:)` to answer a call this session's socket was never
/// asked.
public struct ShownToolCall: Sendable, Hashable, Identifiable {
    /// The model provider's id for the call, the step's `id`.
    public let id: String
    /// The tool's name, the step's `name`.
    public let name: String
    /// The arguments as JSON, or nil when they were too long for the step to keep.
    public let arguments: String?
    /// Who wrote the message that shows the call: its author's user id, `message.author.id`. A
    /// channel can hold other people, and a step one of them posted would run a tool here with
    /// arguments they chose, so only a call on the agent's own reply, `Session.agentID`, is
    /// answered.
    public let writtenBy: String
    /// Whom the call waits for, the step's `target_user_id`. Empty
    /// when the step names nobody, which is the person the conversation is with.
    public let targetUserID: String
    /// The request the call is part of, `support_runtime.command_id`. Empty when the reply has
    /// none.
    public let requestID: String
    /// The turn the call is part of, `support_runtime.turn_id`. Empty when the reply has none.
    public let turnID: String

    public init(
        id: String, name: String, arguments: String?, writtenBy: String, targetUserID: String = "",
        requestID: String = "", turnID: String = ""
    ) {
        self.id = id
        self.name = name
        self.arguments = arguments
        self.writtenBy = writtenBy
        self.targetUserID = targetUserID
        self.requestID = requestID
        self.turnID = turnID
    }
}

/// A call of one of your tools, waiting for the person to allow it.
public struct ToolApprovalRequest: Sendable, Identifiable {
    public let call: AgentEvent.ToolCall
    /// The question the tool asks.
    public let approval: AgentTool.Approval
    let tool: AgentTool

    public var id: String { call.id }

    /// The model's own words for why it wants the call, from the argument the approval names,
    /// or the empty string.
    public var reason: String {
        approval.reasonArgument.flatMap { call.argumentValues[$0]?.stringValue } ?? ""
    }
}
