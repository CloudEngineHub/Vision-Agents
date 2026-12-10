import Foundation
import StreamCore

/// The one identity Stream's own SDKs connect with: the app's key, the user `setUser` named
/// and their token. It is the identity the router is reached with, so chat and video need
/// nothing of their own.
public struct StreamCredentials: Sendable, Hashable {
    public let apiKey: String
    public let user: User
    public let token: String
}

/// How the SDK itself asks for a token, whatever the app handed `setUser`: once, then again
/// after a 401.
typealias FetchToken = @Sendable () async throws -> String

/// The one answer a completion-style token provider gives. Released unanswered, it fails the
/// fetch, so a provider that returned without calling its completion, such as one whose `self`
/// was gone, does not leave the token being fetched forever.
private final class TokenAnswer: Sendable {
    private let waiting: AllocatedUnfairLock<CheckedContinuation<String, any Error>?>

    init(_ continuation: CheckedContinuation<String, any Error>) {
        waiting = AllocatedUnfairLock(continuation)
    }

    func resume(with result: Result<String, any Error>) {
        take()?.resume(with: result)
    }

    deinit {
        take()?.resume(
            throwing: AgentsError.configuration("the token provider let go of its completion without calling it"))
    }

    private func take() -> CheckedContinuation<String, any Error>? {
        waiting.withLock { held in
            defer { held = nil }
            return held
        }
    }
}

/// Where the router is and who is asking.
///
/// A phone holds no secret worth having, so this carries no API secret. A deployment is
/// reached by the app's API key and a token the app's own backend minted for the user, given
/// to `setUser`. A router running locally with nothing in front of it is reached by customer
/// id instead.
public struct Backend: Sendable {
    /// Stream's hosted router in the nearest healthy region.
    public static let defaultURL = URL(string: "https://accelerate.gcp.stream-io-api.com")!

    /// The release this is: the repository's `v` tag a Swift app depends on. A literal, set by
    /// each release, since SwiftPM gives a package no way to read its own version.
    static let version = "0.8.0"

    /// This SDK and its release, as the router reads it: any client named stream-agents- is an SDK.
    static let client = "stream-agents-swift-v\(version)"

    /// Stream's hosted router held to one region, such as us-east4: requests to it are served
    /// there and nowhere else, even when that region is full or down.
    ///
    /// Only the shape of the name is checked: which regions are served is the hosted router's
    /// to say, so offering another needs no release of this SDK. Throws
    /// `AgentsError.configuration` for a name not shaped like a region.
    public static func regionURL(_ region: String) throws -> URL {
        // The match must cover the whole name; `$` would also stop before a trailing newline.
        let shape = region.range(of: "[a-z]+-[a-z]+[0-9]+", options: [.regularExpression, .anchored])
        guard shape == region.startIndex..<region.endIndex,
            let url = URL(string: "https://accelerate-\(region).gcp.stream-io-api.com")
        else {
            throw AgentsError.configuration("\"\(region)\" is not a region, such as us-east4")
        }
        return url
    }

    /// The router's base URL. One given with a trailing slash, such as `http://localhost:8080/`,
    /// is kept without it. A path in it, such as a gateway's `https://gateway.example.com/agents`,
    /// comes before every request's and socket's own.
    public let url: URL

    /// The app's public API key. Beside a customer id it is Stream's alone: the router is still
    /// reached by customer id, and the key is what chat and video connect with.
    public let apiKey: String

    /// Which tenant's agents, calls and configs these are, on a local router.
    public let customerID: String

    /// The session used for both requests and sockets. Sharing one means one connection pool
    /// and one set of timeouts.
    public let urlSession: URLSession

    /// Stream Chat, which a session's conversation is kept in. Tests point it at a server of their
    /// own.
    var chatURL = URL(string: "https://chat.stream-io-api.com")!

    let identity = Identity()
    let guests = Guests()

    public init(apiKey: String, url: URL = Backend.defaultURL, urlSession: URLSession = .shared) {
        self.url = Self.base(url)
        self.apiKey = apiKey
        customerID = ""
        self.urlSession = urlSession
    }

    /// A router running locally with nothing in front of it.
    public init(url: URL, customerID: String, apiKey: String = "", urlSession: URLSession = .shared) {
        self.url = Self.base(url)
        self.apiKey = apiKey
        self.customerID = customerID
        self.urlSession = urlSession
    }

    /// `url` without the slashes it ends in. The generated client joins every path onto it as
    /// text, and the router routes `//v1/...` nowhere.
    private static func base(_ url: URL) -> URL {
        var text = url.absoluteString
        while text.hasSuffix("/") {
            text.removeLast()
        }
        return URL(string: text) ?? url
    }

    /// Who this is acting for, or nil until `setUser`.
    public var user: User? { identity.user }

    /// Says who this device is acting for, and how to prove it.
    ///
    /// `token` is StreamCore's `UserTokenProvider`, so the closure an app hands `StreamVideo`
    /// works here too, called on the main queue. It is asked once, then again after a 401, because a token expires and an hour-long conversation
    /// should not end when it does. An answer after the first is ignored; a completion let go of
    /// without being called fails the request. One kept and never called holds every request
    /// until the next `setUser`.
    ///
    /// On a local router the token is not read, and the user id is what names the end user.
    /// Another user than the one set disconnects the Stream Chat connection and Video client built
    /// for the last one and detaches the sessions opened as them, as `clearUser` does; the same user with
    /// a new token keeps both. A session opened before any user was set, as a local router
    /// allows, is nobody's, and the first `setUser` detaches it.
    public func setUser(_ user: User, token: @escaping UserTokenProvider) {
        identity.set(user, token: { try await Self.ask(token) })
    }

    /// Says who this device is acting for, with a token that will not be refreshed.
    public func setUser(_ user: User, token: String) {
        identity.set(user, token: { token })
    }

    /// Acts as a guest from here on. A guest from `guestUser(store:)` is renewed through that
    /// store once the router refuses their token, which expires a day after it was minted; one
    /// from anywhere else keeps the token it came with.
    public func setUser(_ guest: Guest) {
        identity.set(User(id: guest.id, name: guest.name.isEmpty ? nil : guest.name), token: token(for: guest))
    }

    /// One token from a provider that answers through a completion, asked on the main queue. The
    /// first answer is the one heard, and a completion the provider lets
    /// go of without calling fails the request rather than holding every request after it.
    static func ask(_ provider: @escaping UserTokenProvider) async throws -> String {
        try await withCheckedThrowingContinuation { continuation in
            let answer = TokenAnswer(continuation)
            DispatchQueue.main.async {
                provider { answer.resume(with: $0.map(\.rawValue)) }
            }
        }
    }

    /// Forgets the user, which is what signing out is, and disconnects the Stream Chat connection
    /// and Video client built for them. The Video client the app gave with `use` stays connected.
    ///
    /// Every session opened as them is detached, as `AgentSession.detach()` detaches it: its socket
    /// would go on carrying their conversation and running their tools here. The router keeps each
    /// running, for them to attach to again once they are back.
    public func clearUser() {
        identity.clear()
    }

    /// The key, user and token for Stream Chat, Stream Video or any other Stream product.
    ///
    /// `refresh` is for a token the caller was told has expired: the one held is dropped and
    /// the provider asked again, unless a fresh one is already on its way, so two clients
    /// refreshing at once fetch one token.
    public func streamCredentials(refresh: Bool = false) async throws -> StreamCredentials {
        guard !apiKey.isEmpty, let user = identity.user else {
            throw AgentsError.configuration(
                "Stream Chat and Video need the app's Stream key and a user: build StreamAgents "
                    + "with apiKey and call setUser")
        }
        if refresh {
            identity.refresh()
        }
        return StreamCredentials(apiKey: apiKey, user: user, token: try await identity.token())
    }

    /// Records a Stream client the app owns, so it is used rather than another being built.
    /// It is never disconnected here, and it stays across `setUser`.
    package func give<Client: Sendable>(_ kind: String, _ client: Client) {
        identity.give(kind, client)
    }

    /// The client the app gave for `kind`, or the one built for the current key and user.
    ///
    /// Built once however many sessions ask, keyed before any token is asked for, so a second
    /// session mints nothing. One that failed to open is not kept.
    package func shared<Client: Sendable>(
        _ kind: String,
        open: @escaping @Sendable (StreamCredentials) async throws -> Client,
        disconnect: @escaping @Sendable (Client) async -> Void
    ) async throws -> Client {
        if let given: Client = identity.given(kind) {
            return given
        }
        guard !apiKey.isEmpty, let user = identity.user else {
            throw AgentsError.configuration(
                "\(kind) connects to Stream rather than to the router, so it needs the app's "
                    + "Stream key and a user: build StreamAgents with apiKey and call setUser")
        }
        return try await identity.built(
            "\(kind):\(apiKey):\(user.id)", user: user.id,
            open: { try await open(try await streamCredentials()) },
            disconnect: disconnect)
    }

    /// Refuses the app's own `client`, connected as `connected`, unless that is the user set:
    /// what it opens, `what`, would be somebody else's. With nobody set, as after signing out,
    /// a client still connected can only be the last user's.
    package func check(_ client: String, connectedAs connected: String, opening what: String) throws {
        let user = identity.user
        guard connected != user?.id else { return }
        throw AgentsError.configuration(
            "the \(client) client is connected as \(connected) but "
                + (user.map { "setUser named \($0.id)" } ?? "no user is set")
                + ": connect it as the same user, or the \(what) is somebody else's")
    }

    /// Disconnects every Stream client built here. The ones the app gave are left alone.
    func disconnectStream() async {
        await identity.disconnectBuilt()
    }

    /// WebSocket subprotocol negotiated with the router.
    static let wsProtocol = "stream-agents.v1"
    /// WebSocket subprotocol prefix carrying the JWT.
    static let wsAuthProtocolPrefix = "stream-auth."

    /// Builds an unsigned noauth JWT with `alg` unset (`{"typ":"JWT"}`) and an empty signature.
    static func unsignedToken(appID: String, userID: String?) -> String {
        var claims: [String: String] = ["app_id": appID]
        if let userID, !userID.isEmpty {
            claims["kind"] = "authenticated"
            claims["user_id"] = userID
        } else {
            claims["kind"] = "anonymous"
        }
        let header = base64URL(Data("{\"typ\":\"JWT\"}".utf8))
        let payloadData = (try? JSONSerialization.data(withJSONObject: claims, options: [.sortedKeys])) ?? Data("{}".utf8)
        return "\(header).\(base64URL(payloadData))."
    }

    private static func base64URL(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    /// The headers every request and every socket handshake carries:
    /// `Authorization: Bearer <jwt>` and `X-Stream-Client`.
    func headers() async throws -> [String: String] {
        var headers = ["X-Stream-Client": Self.client]
        if customerID.isEmpty {
            guard !apiKey.isEmpty else {
                throw AgentsError.configuration("pass an apiKey, or a customerID for a local router")
            }
            headers["Authorization"] = "Bearer \(try await identity.token())"
            return headers
        }
        headers["Authorization"] = "Bearer \(Self.unsignedToken(appID: customerID, userID: identity.user?.id))"
        return headers
    }

    /// Whether this device holds the app's key and nobody to act for yet, or acts for a guest it
    /// has a store for, which is how a guest is asked for anonymously (`?api_key=` and no
    /// `Authorization` header).
    var anonymous: Bool {
        guard customerID.isEmpty, !apiKey.isEmpty else { return false }
        guard let user = identity.user else { return true }
        return guests.store(of: user.id) != nil
    }

    /// Drops the token a request carrying `refused` was refused for, so the next request asks
    /// the provider again, unless a fresher one was fetched since or one is being fetched.
    func expireToken(_ refused: [String: String], sentFor: String?) -> Bool {
        guard customerID.isEmpty, let authorization = refused["Authorization"] else { return false }
        return identity.expire(String(authorization.dropFirst("Bearer ".count)), sentFor: sentFor)
    }

    /// The query every request and socket carries: `?api_key=` when authenticating with an API key.
    var credentialQuery: [URLQueryItem] {
        if customerID.isEmpty { return [URLQueryItem(name: "api_key", value: apiKey)] }
        return []
    }

    /// The socket URL for a path under the router: after the path of its address, as the generated
    /// client puts every request's.
    func socketURL(path: String, query: [String: String] = [:]) -> URL {
        var components = URLComponents(url: url, resolvingAgainstBaseURL: false)!
        components.scheme = components.scheme == "https" ? "wss" : "ws"
        components.path += path
        let items =
            credentialQuery
            + query.sorted { $0.key < $1.key }.map { URLQueryItem(name: $0.key, value: $0.value) }
        components.queryItems = items.isEmpty ? nil : items
        return components.url!
    }
}

/// The user a backend acts for, their token, the Stream clients connected as them and the
/// sessions opened as them, shared by every copy of that backend.
///
/// A token is fetched once however many requests are waiting for it, and kept until a 401
/// says it expired. A 401 for a token fetched before it says nothing about it.
final class Identity: Sendable {
    private struct State {
        var user: User?
        var provider: FetchToken?
        var token: Task<String, any Error>?
        /// What `token` was fetched as, once it has finished: what a 401 is checked against,
        /// and what makes it one a refresh may drop.
        var fetched: String?
        /// The app's own clients by kind, kept whoever signs in.
        var given: [String: any Sendable] = [:]
        /// The clients built here, by kind, key and user.
        var built: [String: Built] = [:]
        /// Disconnecting the clients built for whoever signed out or was replaced, which a client
        /// built next waits for, so two of a kind are never connected at once.
        var leaving: Task<Void, Never>?
        /// The sessions opened here, which whoever they were opened as signing out or being
        /// replaced detaches.
        var sessions: [ObjectIdentifier: Opened] = [:]
    }

    /// A session, held weakly, and the user it was opened as: empty for nobody.
    private struct Opened {
        let user: String
        weak var session: AgentSession?
    }

    private struct Built {
        /// Who it is connected as.
        let user: String
        let opening: Task<any Sendable, any Error>
        let disconnect: @Sendable (any Sendable) async -> Void
    }

    private let state = AllocatedUnfairLock(State())

    var user: User? { state.withLock { $0.user } }

    /// Acts for `user` from here on. The clients built for anybody else are disconnected and the
    /// sessions opened as anybody else detached: they would go on receiving what was theirs.
    func set(_ user: User, token: @escaping FetchToken) {
        let detached = state.withLock {
            let left = $0.built.values.filter { $0.user != user.id }
            let detached = $0.sessions.values.filter { $0.user != user.id }.compactMap(\.session)
            $0 = State(
                user: user, provider: token, given: $0.given, built: $0.built.filter { $0.value.user == user.id },
                leaving: Self.disconnecting(left, after: $0.leaving),
                sessions: $0.sessions.filter { $0.value.user == user.id })
            return detached
        }
        Self.detach(detached)
    }

    func clear() {
        let detached = state.withLock {
            let detached = $0.sessions.values.compactMap(\.session)
            $0 = State(given: $0.given, leaving: Self.disconnecting(Array($0.built.values), after: $0.leaving))
            return detached
        }
        Self.detach(detached)
    }

    /// Remembers `session`, opened as whoever this acts for now, so that their signing out or
    /// being replaced detaches it.
    func opened(_ session: AgentSession) {
        state.withLock {
            $0.sessions = $0.sessions.filter { $0.value.session != nil }
            $0.sessions[ObjectIdentifier(session)] = Opened(user: $0.user?.id ?? "", session: session)
        }
    }

    /// Detaches each of `sessions`, at once and each on its own, as `detach()` does: what is still
    /// running is stopped and the socket closed, and the session left running on the router.
    private static func detach(_ sessions: [AgentSession]) {
        for session in sessions {
            Task { @MainActor in await session.detach() }
        }
    }

    /// Drops the token held if it is `refused`. One fetched since, or still being fetched, is
    /// kept: it is what the refused request is tried again with. Nothing is dropped or retried
    /// once the user is no longer `sentFor`, whom the request was sent for.
    func expire(_ refused: String, sentFor: String?) -> Bool {
        state.withLock {
            guard $0.user?.id == sentFor else { return false }
            if $0.fetched == refused {
                $0.token = nil
                $0.fetched = nil
            }
            return $0.provider != nil
        }
    }

    /// Drops the token held, unless the one held is still being fetched.
    func refresh() {
        state.withLock {
            if $0.fetched != nil {
                $0.token = nil
                $0.fetched = nil
            }
        }
    }

    func token() async throws -> String {
        let pending: Task<String, any Error>? = state.withLock {
            if let token = $0.token { return token }
            guard let provider = $0.provider else { return nil }
            let token = Task { try await provider() }
            $0.token = token
            $0.fetched = nil
            return token
        }
        guard let pending else {
            throw AgentsError.configuration(
                "an api key needs a user token to go with it; call setUser first")
        }
        do {
            let token = try await pending.value
            state.withLock { if $0.token == pending { $0.fetched = token } }
            return token
        } catch {
            // A token that could not be had is asked for again next time, not remembered.
            state.withLock { if $0.token == pending { $0.token = nil } }
            throw error
        }
    }

    func give<Client: Sendable>(_ kind: String, _ client: Client) {
        state.withLock { $0.given[kind] = client }
    }

    func given<Client: Sendable>(_ kind: String) -> Client? {
        state.withLock { $0.given[kind] as? Client }
    }

    func built<Client: Sendable>(
        _ key: String, user: String,
        open: @escaping @Sendable () async throws -> Client,
        disconnect: @escaping @Sendable (Client) async -> Void
    ) async throws -> Client {
        let opening = state.withLock {
            if let built = $0.built[key] { return built.opening }
            let leaving = $0.leaving
            let opening = Task<any Sendable, any Error> {
                await leaving?.value
                return try await open()
            }
            $0.built[key] = Built(
                user: user,
                opening: opening,
                disconnect: { client in
                    if let client = client as? Client { await disconnect(client) }
                })
            return opening
        }
        do {
            guard let client = try await opening.value as? Client else {
                throw AgentsError.configuration("\(key) was opened as another kind of client")
            }
            return client
        } catch {
            state.withLock { if $0.built[key]?.opening == opening { $0.built[key] = nil } }
            throw error
        }
    }

    func disconnectBuilt() async {
        let (built, leaving) = state.withLock {
            let built = Array($0.built.values)
            $0.built = [:]
            return (built, $0.leaving)
        }
        await leaving?.value
        await Self.disconnect(built)
    }

    /// Disconnects `built` once what was being disconnected before is, or hands back what was.
    private static func disconnecting(_ built: [Built], after earlier: Task<Void, Never>?) -> Task<Void, Never>? {
        guard !built.isEmpty else { return earlier }
        return Task {
            await earlier?.value
            await disconnect(built)
        }
    }

    private static func disconnect(_ built: [Built]) async {
        for entry in built {
            // One that never opened has nothing to disconnect, and its opener was told why.
            guard let client = try? await entry.opening.value else { continue }
            await entry.disconnect(client)
        }
    }
}

/// Puts the backend's credentials on every request the generated client makes, and asks for
/// a fresh token once when the router says the one it had expired.
struct CredentialMiddleware: DefaultAPIClientMiddleware {
    let backend: Backend

    func intercept(
        _ request: Request,
        next: (Request) async throws -> (Data, URLResponse)
    ) async throws -> (Data, URLResponse) {
        if request.url.path.hasSuffix("/v1/agents/guests"), backend.anonymous {
            let answer = try await next(
                credentialed(request, ["X-Stream-Client": Backend.client]))
            guard (answer.1 as? HTTPURLResponse)?.statusCode != 401 else {
                throw AgentsError.configuration(anonymousGuestRefused)
            }
            return answer
        }
        // Read before the token is: a body written for this user is never sent again as another.
        let sentFor = backend.identity.user?.id
        let headers = try await backend.headers()
        let answer = try await next(credentialed(request, headers))
        guard (answer.1 as? HTTPURLResponse)?.statusCode == 401, backend.expireToken(headers, sentFor: sentFor)
        else { return answer }
        return try await next(credentialed(request, try await backend.headers()))
    }

    private func credentialed(_ request: Request, _ headers: [String: String]) -> Request {
        var request = request
        request.headers.merge(headers) { _, new in new }
        request.queryParams += backend.credentialQuery
        return request
    }
}

/// Refuses a request whose path has a segment that names nothing, before it goes out: an id or
/// a name that was empty, `.` or `..`.
///
/// The generated client escapes a path parameter for a path, which leaves dots as they are, and
/// URLSession sends them as written. A proxy that normalizes paths would then take `..` as going
/// up, and `remove(toolNamed: "..")` would delete the session itself.
struct SegmentMiddleware: DefaultAPIClientMiddleware {
    func intercept(
        _ request: Request,
        next: (Request) async throws -> (Data, URLResponse)
    ) async throws -> (Data, URLResponse) {
        // Encoded, as sent: `URL.path` drops a trailing slash, which is where an empty last id is.
        let path = URLComponents(url: request.url, resolvingAgainstBaseURL: false)?.percentEncodedPath ?? ""
        let segments = path.split(separator: "/", omittingEmptySubsequences: false).dropFirst()
        if segments.contains(where: { $0.isEmpty || $0 == "." || $0 == ".." }) {
            throw AgentsError.configuration(
                "\(path) has a segment that names nothing: an id or a name cannot be empty, . or ..")
        }
        return try await next(request)
    }
}

/// Throws every answer that is not a success as the `HTTPFailure` it reports, before the
/// generated client reads it.
///
/// Every status goes through here, documented or not, because the generated client reads no
/// headers to take `X-Request-Id` from, and because a body that is not the envelope under a
/// documented status would otherwise fail to decode and read as an unreadable success.
struct FailureMiddleware: DefaultAPIClientMiddleware {
    func intercept(
        _ request: Request,
        next: (Request) async throws -> (Data, URLResponse)
    ) async throws -> (Data, URLResponse) {
        let (data, response) = try await next(request)
        if let response = response as? HTTPURLResponse, !(200..<300).contains(response.statusCode) {
            throw AgentsError.http(HTTPFailure(response, body: data.prefix(maximumFailureBody)))
        }
        // The generated client decodes every success, an operation answering nothing included,
        // so a 204 with no body reads as the empty object.
        return (data.isEmpty ? Data("{}".utf8) : data, response)
    }
}

/// Sends a request over the backend's session and hands back whatever answered, so the
/// middlewares see every status. A request given up because its task was cancelled throws
/// `CancellationError`, which is how a view that went away is told apart from a lost
/// connection.
struct RouterTransport: DefaultAPITransport {
    let urlSession: URLSession

    func execute(request: Request) async throws -> (Data, URLResponse) {
        do {
            return try await urlSession.data(for: request.urlRequest())
        } catch where Task.isCancelled {
            throw CancellationError()
        }
    }
}

/// Reads the timestamps the router actually sends.
///
/// Go's `time.Time` marshals to RFC 3339 with however many fractional digits the value needs
/// and none when it needs none, so one timestamp is `...:50.89279Z` and the next is `...:50Z`.
/// A reader that expects one or the other is how a client ends up refusing a perfectly good
/// agent config. Before iOS 26, a format style that includes fractional seconds refuses a
/// timestamp without them, so one that does not is the second reading.
struct RouterDates {
    private let iso8601 = Date.ISO8601FormatStyle(includingFractionalSeconds: true)
    private let wholeSeconds = Date.ISO8601FormatStyle(timeZoneSeparator: .colon)

    func encode(_ date: Date) -> String {
        iso8601.format(date)
    }

    func decode(_ string: String) throws -> Date {
        guard let date = (try? iso8601.parse(string)) ?? (try? wholeSeconds.parse(string)) else {
            throw AgentsError.unreadable("\(string) is not a timestamp")
        }
        return date
    }
}

/// What the generated client reads and writes with: every timestamp through `RouterDates`.
extension JSONDecoder {
    static let `default`: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            try RouterDates().decode(decoder.singleValueContainer().decode(String.self))
        }
        return decoder
    }()
}

extension JSONEncoder {
    static let `default`: JSONEncoder = {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(RouterDates().encode(date))
        }
        return encoder
    }()
}

extension Backend {
    /// The generated client, already carrying the credentials.
    ///
    /// The transport is a parameter so a test can answer requests itself without a server and
    /// without pretending to be `URLSession`.
    func client(transport: (any DefaultAPITransport)? = nil) -> DefaultAPI {
        DefaultAPI(
            basePath: url.absoluteString,
            transport: transport ?? RouterTransport(urlSession: urlSession),
            // Outermost, so nothing is asked for a path that names nothing, and a 401 is a failure
            // only once the credentials have had their retry.
            middlewares: [SegmentMiddleware(), FailureMiddleware(), CredentialMiddleware(backend: self)])
    }
}
