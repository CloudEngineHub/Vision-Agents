import Foundation
// `User`, `RawJSON` and `UserToken` cross the public API, so an app importing this has them, as
// Stream Video hands over its own.
@_exported import StreamCore
// `AIAppearance` is made from these. Only the tokens: StreamCoreUI's other names, such as
// `ImageResize` and `BoxShadow`, would clash with StreamChatCommonUI's for apps that import both.
@_exported import class StreamCoreUI.DesignSystemTokens

/// What a session should be, for the cases the shorthands do not cover.
///
/// Everything is optional because everything has an answer already: a named config decides
/// what it does not say, and the router decides what the config does not. Setting a field here
/// overrides both, for this session only.
public struct SessionOptions: Sendable {
    /// The id to hold the session by, so a caller knows it before the session exists: up to
    /// 64 letters, digits, `-` and `_` no session has had. Nil lets the router choose one.
    public var id: String?
    /// The agent to talk to, by the name its config was synced under. The router resolves
    /// it, and refuses a name that matches nothing rather than starting an agent with no
    /// config.
    public var agent: String?
    /// An agent config to start from, by id, for a caller that holds one instead of a name.
    public var configID: String?
    /// Has the agent join the session's own call, `agent:<session id>`, as soon as it opens.
    /// False holds the conversation in writing until `AgentSession.startVoice` starts it.
    public var startVoice = false
    /// Writes nothing down: no transcript, no memory.
    public var incognito: Bool?
    public var title: String?
    public var description: String?
    public var projectID: String?
    /// Your own labels, handed back untouched.
    public var custom: [String: RawJSON] = [:]
    /// Has the agent remember the signed-in user: what it learned about them before is recalled
    /// here, and what it learns here is kept for their next session. Nil remembers nothing, and
    /// an incognito session never does.
    public var memory: Memory?
    /// The user's IANA zone, such as `Europe/Amsterdam`, which the device knows and the router
    /// does not. The agent reads dates in it, and it is remembered as the user's for the
    /// scheduled tasks that follow.
    ///
    /// It starts as this device's zone, `TimeZone.current` as it is when the options are made.
    /// A device zone with no IANA name, such as a bare offset like `GMT+0100`, starts it as nil
    /// instead, since the router refuses a zone it does not know and the session with it. Set it
    /// to name another zone, which is sent as it is, or to nil to send none.
    public var timezone: String?
    /// Functions of yours the agent may call, answered on this device.
    public var tools: [AgentTool] = []
    /// How long the model waits for the result of a tool, one of `tools` or a worker's, in
    /// seconds. Nil or zero is 30 seconds. A tool's own `AgentTool.timeout` replaces it for that
    /// tool. In a written conversation a call that asks first waits for the person's answer
    /// within it too.
    public var toolTimeout: TimeInterval?
    /// Whether to watch the conversation over its socket, which is what answers `tools` and
    /// reports what the agent is doing as it happens. False opens it with no socket and no
    /// tools: ask through `responses.create` and read the turn back from `responses`.
    public var watch = true
    /// Where a sign-in the conversation asks for goes back to. Name your app's own scheme in
    /// reverse domain form, such as `com.example.app:/connected`, and the router hands the web
    /// authentication sheet back to the app. It is kept with the session, so a conversation
    /// carried on later goes back there too. Nil sends the sign-in back to the dashboard, which a
    /// phone cannot open.
    public var returnURL: URL?
    /// Whether the model is told its config's UI instructions in this session. False is for an
    /// app that shows no UI: they are left out and prose is the expected answer, but it does not
    /// prevent the model from writing UI, and a block it writes still reaches the reply. Nil
    /// leaves them in. Reopening the session keeps it.
    public var ui: Bool?

    public init(agent: String? = nil, tools: [AgentTool] = []) {
        self.init(agent: agent, deviceZone: TimeZone.current.identifier)
        self.tools = tools
    }

    /// Options whose zone starts as `deviceZone` rather than this device's, for a test.
    init(agent: String?, deviceZone: String) {
        self.agent = agent
        timezone = Self.ianaZone(deviceZone)
    }

    /// `identifier` when it reads as an IANA zone, a region and a place such as
    /// `Europe/Amsterdam` or UTC under either of its names, and nil when it does not. A device can
    /// name its zone by an offset instead, which is no zone the router knows.
    static func ianaZone(_ identifier: String) -> String? {
        identifier.contains("/") || identifier == "UTC" || identifier == "GMT" ? identifier : nil
    }

    /// What a session remembers about the user `setUser` named. It is always theirs: a device
    /// recalls nobody else's.
    public struct Memory: Sendable, Hashable {
        /// Your own labels, which narrow what is recalled. They cannot widen it past the user, and
        /// since a device may set them or leave them out, they keep none of the user's other
        /// memories out of reach: memories a user must not reach across groups, such as
        /// workspaces, need a user id per group, which your backend names.
        public var filter: [String: String]
        /// Narrows what is recalled to one of your apps sharing a memory account. As with
        /// `filter`, a device may leave it out, so it keeps nothing of the user's out of reach.
        public var appID: String?

        public init(filter: [String: String] = [:], appID: String? = nil) {
            self.filter = filter
            self.appID = appID
        }
    }
}

/// The router, as a phone sees it.
///
/// A few lines get a conversation going:
///
///     let agents = StreamAgents(apiKey: "your_api_key")
///     agents.setUser(User(id: "jlahey")) { completion in
///         Task {
///             do { completion(.success(UserToken(rawValue: try await yourBackend.agentToken()))) }
///             catch { completion(.failure(error)) }
///         }
///     }
///     let session = try await agents.agent("myagent").sessions.create()
///     let turn = try await session.responses.create("Where is order 1042?")
///
/// Opening a conversation, reading back its turns, going back to one of them, branching off
/// and ending it is the whole of what is here, because it is the whole of what the router
/// lets a device do. What an agent is configured as and a token to join a call with are
/// server-side only: they belong to a backend, which has the Go or the Python SDK, and which
/// hands down what the app needs.
public struct StreamAgents: Sendable {
    public let backend: Backend

    public init(apiKey: String, url: URL = Backend.defaultURL, urlSession: URLSession = .shared) {
        backend = Backend(apiKey: apiKey, url: url, urlSession: urlSession)
    }

    /// A router running locally with nothing in front of it. `apiKey` is only for Stream Chat
    /// and Video, which connect with it as the user `setUser` names.
    public init(url: URL, customerID: String, apiKey: String = "", urlSession: URLSession = .shared) {
        backend = Backend(url: url, customerID: customerID, apiKey: apiKey, urlSession: urlSession)
    }

    public init(backend: Backend) {
        self.backend = backend
    }

    /// Every conversation this caller has, whichever agent holds it.
    public var sessions: Sessions { Sessions(agents: self, agent: nil) }

    /// The reminders and later work agents hold for this user.
    public var scheduledTasks: ScheduledTasks { ScheduledTasks(backend: backend) }

    /// Says who this device is acting for, and how to prove it, with StreamCore's
    /// `UserTokenProvider`: the closure an app hands `StreamVideo` works here too. See
    /// `Backend.setUser`: another user than the one set disconnects the Stream clients built for
    /// the last one and detaches the sessions opened as them.
    public func setUser(_ user: User, token: @escaping UserTokenProvider) {
        backend.setUser(user, token: token)
    }

    /// Says who this device is acting for, with a token that will not be refreshed.
    public func setUser(_ user: User, token: String) {
        backend.setUser(user, token: token)
    }

    /// Acts as this guest from here on. A guest from `guestUser(store:)` is renewed through that
    /// store once the router refuses their token, which lasts a day, so an app left running
    /// carries on as them.
    public func setUser(_ guest: Guest) {
        backend.setUser(guest)
    }

    /// Forgets the user, which is what signing out is, and disconnects the Stream Chat connection
    /// and Video client built for them. The Video client the app gave with `use` stays connected.
    /// Every session
    /// opened as them is detached, and left running on the router for them to attach to again.
    public func clearUser() {
        backend.clearUser()
    }

    /// Gets or creates a guest, so somebody can talk to an agent before they sign up.
    ///
    /// Remembered in `store` where there is one, so the next launch is the same guest and not
    /// a second one with an empty history. Once its token expires it comes back with the
    /// refresh secret the store keeps beside it, which works once; a store that lost it, or
    /// holds one already spent, gets a new guest. Pass it to `setUser` to act as them. With no user
    /// set it is asked for anonymously, which a router must admit; one that does not is
    /// answered with a guest your backend mints instead. One address minting too many new guests
    /// is refused with a 429 `rate_limited`, whose `HTTPFailure.retryAfter` says when to ask
    /// again. A renewal that `forgetGuest` or a fresh guest overtook writes nothing back and
    /// throws `AgentsError.configuration`, leaving the store as they left it. Moving a
    /// guest's conversations onto the account they turn out to be is server-side only: it is
    /// the backend that just authenticated them that knows which guest they were.
    public func guestUser(
        _ options: GuestOptions = GuestOptions(), store: (any GuestStore)? = nil
    ) async throws -> Guest {
        try await backend.guest(options, store: store)
    }

    /// Forgets the remembered guest without minting another, which is what signing out is, and
    /// disconnects the Stream clients built for them and detaches their sessions, as `clearUser`
    /// does. A renewal of their token, still running or starting after this, is not written back,
    /// so the next launch does not sign them in again, and what it was for fails. A guest from
    /// the store set again keeps the token they came with. A store that fails to clear throws
    /// and leaves the user set.
    public func forgetGuest(store: any GuestStore) throws {
        try backend.forgetGuest(store)
    }

    /// Disconnects the Stream Chat connection and Video client built for the app's sessions. A
    /// Video client the app handed over with `use` is its own and stays connected; closing a
    /// session disconnects nothing.
    public func disconnect() async {
        await backend.disconnectStream()
    }

    /// One agent, by the name its config was synced under.
    public func agent(_ name: String) -> Agent {
        Agent(agents: self, name: name)
    }

    /// Looking something up under a stored router config, which is what decides the model.
    /// Without one, every call says what it wants for itself.
    public func router(config: String = "", tags: [String: String] = [:]) -> Router {
        Router(backend: backend, config: config, tags: tags)
    }

    /// Holds a conversation in writing: no call is joined, nothing is transcribed or spoken.
    ///
    /// The replies still come through the model with the same instructions, skills and
    /// knowledge a call would have had, and arrive as deltas on the session's socket. It opens
    /// as `sessions.create` does: watched by the time it returns, so its tools are answered from
    /// the first turn.
    public func chat(agent: String? = nil, tools: [AgentTool] = []) async throws -> AgentSession {
        try await chat(SessionOptions(agent: agent, tools: tools))
    }

    /// Holds a conversation in writing, configured in full. `startVoice` is ignored.
    public func chat(_ options: SessionOptions) async throws -> AgentSession {
        var options = options
        options.startVoice = false
        return try await sessions.create(options)
    }

    /// Opens a session, and with `start` watches it before returning. One whose socket cannot
    /// open is stopped rather than left with nobody watching it, and the failure thrown.
    func open(_ options: SessionOptions, start: Bool) async throws -> AgentSession {
        guard options.watch else {
            // Unwatched, no tool is run here, so none is declared.
            var options = options
            options.tools = []
            return await AgentSession(
                backend: backend, session: try await createSession(options), tools: [], watched: false)
        }
        let session = await AgentSession(
            backend: backend, session: try await createSession(options), tools: options.tools,
            toolTimeout: options.toolTimeout)
        guard start else { return session }
        await session.start()
        if Task.isCancelled {
            await session.close()
            throw CancellationError()
        }
        if let failure = await session.failure {
            await session.close()
            throw failure
        }
        return session
    }

    /// Starts a session without following it, for a caller building its own state layer.
    public func createSession(_ options: SessionOptions) async throws -> Session {
        let body = CreateSessionRequest(
            agent: options.agent.flatMap { $0.isEmpty ? nil : $0 },
            configId: options.configID.flatMap { $0.isEmpty ? nil : $0 },
            custom: options.custom.isEmpty ? nil : options.custom,
            description: options.description,
            id: options.id.flatMap { $0.isEmpty ? nil : $0 },
            incognito: options.incognito,
            // The router keeps a device's memories under the user in its token, so a device sends no user id.
            memory: options.memory.map {
                SessionMemory(appId: $0.appID, enabled: true, filter: $0.filter.isEmpty ? nil : $0.filter)
            },
            projectId: options.projectID,
            returnUrl: options.returnURL?.absoluteString,
            startVoice: options.startVoice ? true : nil,
            timezone: options.timezone,
            title: options.title,
            // The router counts it in nanoseconds, where the longest an Int holds overflows into its
            // default, so a longer time is the longest an Int32 holds, as Kotlin sends.
            toolTimeoutMs: options.toolTimeout.map { Int(Int32(clamping: $0.wholeMilliseconds)) },
            tools: options.tools.map(\.schema),
            ui: options.ui)

        return Session(try await call { try await $0.createSession(createSessionRequest: body) })
    }

    private func call<T>(_ body: (DefaultAPI) async throws -> T) async throws -> T {
        try await backend.call(body)
    }
}

/// One agent, and the conversations held with it.
public struct Agent: Sendable {
    /// The name the agent's config was synced under.
    public let name: String

    /// This agent's conversations: opening one names it, and listing is narrowed to it.
    public let sessions: Sessions

    init(agents: StreamAgents, name: String) {
        self.name = name
        sessions = Sessions(agents: agents, agent: name)
    }
}

/// Conversations: opening one, finding the ones there were, and everything done to one by its
/// id.
///
/// From `Agent.sessions` opening names that agent, and listing is narrowed to it. A call by id
/// acts on that session whichever agent holds it.
public struct Sessions: Sendable {
    private let agents: StreamAgents
    private let agent: String?

    init(agents: StreamAgents, agent: String?) {
        self.agents = agents
        self.agent = agent
    }

    /// Opens a conversation and starts watching it, returning once the router is sending it
    /// here: the tools in `options` are answered on this device from the first turn. It is held
    /// in writing unless `options.startVoice` puts the agent on its call.
    ///
    /// Ask it things with `responses`. With `options.watch` false it opens with no socket and
    /// no tools, and what needs the socket throws, saying so.
    public func create(_ options: SessionOptions = SessionOptions()) async throws -> AgentSession {
        var options = options
        if options.agent == nil { options.agent = agent }
        return try await agents.open(options, start: true)
    }

    /// One page of this caller's conversations, the ones that ended included: the ones
    /// `filter` matches, in the order `sort` says, which is last answered first when it is nil.
    /// `limit` is up to 200 and 25 when nil. Pass the page's `nextCursor` as `cursor` for the
    /// next one, with the same filter and sort.
    ///
    /// ```swift
    /// let page = try await agent.sessions.query(
    ///     filter: .or([.projectID("a"), .projectID("b")]),
    ///     sort: [.pinned, .lastMessageAt()], limit: 20)
    /// ```
    ///
    /// Only ever this caller's own. The router owns a session by whoever opened it, so a
    /// device is never told about anybody else's conversation.
    public func query(
        filter: SessionFilter? = nil, sort: [SessionSort]? = nil, limit: Int? = nil,
        cursor: String? = nil
    ) async throws -> Page<Session> {
        try await sessions(
            SessionQueryBody(filter: filter, agent: agent, sort: sort, limit: limit, cursor: cursor))
    }

    /// Finds conversations by their title, description, project and agent name, best match
    /// first, among the ones `filter` matches. What was said is not searched. It pages the way
    /// `query` does, and takes no sort: a search is in order of relevance.
    public func search(
        _ text: String, filter: SessionFilter? = nil, limit: Int? = nil, cursor: String? = nil
    ) async throws -> Page<Session> {
        try await sessions(
            SessionQueryBody(filter: filter, agent: agent, text: text, limit: limit, cursor: cursor))
    }

    /// One conversation, whether or not it is still being held.
    public func get(_ id: String) async throws -> Session {
        Session(try await agents.backend.call { try await $0.getSession(id: id) })
    }

    /// Renames, relabels, pins or unpins a conversation, running or ended. Nil leaves a field
    /// as it is, `custom` replaces the labels whole, and `pinned` true pins it and false unpins.
    @discardableResult
    public func update(
        _ id: String, title: String? = nil, description: String? = nil,
        custom: [String: RawJSON]? = nil, pinned: Bool? = nil
    ) async throws -> Session {
        let body = UpdateSessionRequest(
            custom: custom, description: description, pinned: pinned, title: title)
        return Session(
            try await agents.backend.call { try await $0.updateSession(id: id, updateSessionRequest: body) })
    }

    /// Pins a conversation, which `SessionSort.pinned` lists first. Its `pinnedAt` says when,
    /// and pinning one already pinned keeps the time it was first pinned. A pin does not move
    /// it in the last answered order.
    @discardableResult
    public func pin(_ id: String) async throws -> Session {
        try await update(id, pinned: true)
    }

    /// Unpins a conversation. Unpinning one that is not pinned does nothing.
    @discardableResult
    public func unpin(_ id: String) async throws -> Session {
        try await update(id, pinned: false)
    }

    /// Has the agent join a session's call, `agent:<session id>`, and carry the conversation on
    /// there. Starting voice that is already on does nothing.
    @discardableResult
    public func startVoice(_ id: String) async throws -> Session {
        Session(
            try await agents.backend.call {
                try await $0.startSessionVoice(id: id, startSessionVoiceRequest: .init())
            })
    }

    /// Takes the agent off a session's call and carries the conversation on in writing.
    /// Stopping voice that is off does nothing.
    @discardableResult
    public func stopVoice(_ id: String) async throws -> Session {
        Session(try await agents.backend.call { try await $0.stopSessionVoice(id: id) })
    }

    /// Deletes a conversation, running or ended: it is stopped, and its turns and what it
    /// remembered are deleted with it.
    public func delete(_ id: String) async throws {
        try await agents.backend.call { try await $0.deleteSession(id: id) }
    }

    /// A session's turns, for one read back from `query` rather than held: listing them, the
    /// items of each, and going back to one with `rewind(to:)`.
    public func responses(_ sessionID: String) -> Responses {
        Responses(backend: agents.backend, sessionID: sessionID)
    }

    /// Follows a session this caller already has open, without creating one.
    ///
    /// Use this when the app opened a session and is coming back to it — after a relaunch,
    /// or on another screen — which is how a conversation is carried on. A session opened by
    /// somebody else is not found, because reading one is reading a conversation. One whose
    /// socket cannot open throws why, and is left running.
    ///
    /// With `start` false it comes back before its socket opens, which can take seconds while
    /// the router carries an ended conversation on, so a screen can show the conversation's
    /// channel meanwhile. `start()` then follows it, and `failure` says why it could not.
    ///
    /// `tools` are what answer the tools the session was opened with: the router hands this
    /// device the calls of its side's tools, and offers the model nothing new. A tool the session
    /// never had is given to it with `add(tools:)`.
    public func attach(_ id: String, tools: [AgentTool] = [], start: Bool = true) async throws -> AgentSession {
        let session = try await get(id)
        let attached = await AgentSession(backend: agents.backend, session: session, tools: tools)
        guard start else { return attached }
        await attached.start()
        if let failure = await attached.failure {
            await attached.detach()
            throw failure
        }
        return attached
    }

    /// Resumes an existing session by `id`, returning a live ``AgentSession`` connected to it.
    ///
    /// Equivalent to ``attach(_:tools:start:)``.
    public func resume(_ id: String, tools: [AgentTool] = [], start: Bool = true) async throws -> AgentSession {
        try await attach(id, tools: tools, start: start)
    }

    /// Stops a session, which is how the agent leaves. What it recorded and remembered is
    /// kept; `delete` takes it away.
    public func close(_ id: String) async throws {
        try await agents.backend.call { try await $0.stopSession(id: id) }
    }

    /// Continues a conversation as a new session held in writing, leaving the parent as it was.
    ///
    /// Follow the fork the way any session is followed, with `attach(_:)`.
    public func fork(_ id: String, _ options: ForkOptions = ForkOptions()) async throws -> Session {
        let body = ForkSessionRequest(
            agent: options.agent.flatMap { $0.isEmpty ? nil : $0 },
            configId: options.configID.flatMap { $0.isEmpty ? nil : $0 },
            custom: options.custom,
            description: options.description,
            incognito: options.incognito,
            messages: options.withoutHistory ? false : nil,
            projectId: options.projectID,
            responseId: options.responseID.flatMap { $0.isEmpty ? nil : $0 },
            title: options.title)

        return Session(try await agents.backend.call { try await $0.forkSession(id: id, forkSessionRequest: body) })
    }

    private func sessions(_ body: SessionQueryBody) async throws -> Page<Session> {
        let page = try await agents.backend.call { try await $0.querySessions(body: body) }
        return Page(
            items: page.items.map(Session.init), hasMore: page.hasMore, nextCursor: page.nextCursor)
    }
}

extension DefaultAPI {
    /// `querySessions` with the hand-written body, over the generated client's own request
    /// path, so the credentials and the failure handling are the ones every other call gets.
    func querySessions(body: SessionQueryBody) async throws -> SessionPage {
        let request = try makeRequest(
            uriPath: "/v1/agents/sessions/query", httpMethod: "POST", request: body)
        return try await send(request: request) {
            try self.jsonDecoder.decode(SessionPage.self, from: $0)
        }
    }
}

extension Backend {
    /// Runs one request, reporting a transport failure as one and leaving cancellation alone.
    func call<T>(_ body: (DefaultAPI) async throws -> T) async throws -> T {
        do {
            return try await body(client())
        } catch is CancellationError {
            throw CancellationError()
        } catch let error as AgentsError {
            throw error
        } catch let error as DecodingError {
            // A response arrived, so this is a success whose body did not read.
            throw AgentsError.unreadable("\(error)")
        } catch {
            throw AgentsError.transport(error)
        }
    }
}
