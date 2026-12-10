import Foundation
import Testing
import os

@testable import StreamAgentsCore

@Suite struct StreamCredentialsTests {
    @Test func theTokenIsAskedForOnceAndAgainOnlyOnARefresh() async throws {
        let asked = Tally()
        let backend = Backend(apiKey: "key")
        backend.identity.set(User(id: "john", name: "John")) { "token-\(await asked.add())" }

        let first = try await backend.streamCredentials()
        let again = try await backend.streamCredentials()
        let refreshed = try await backend.streamCredentials(refresh: true)

        #expect(first == StreamCredentials(apiKey: "key", user: User(id: "john", name: "John"), token: "token-1"))
        #expect(again.token == "token-1")
        #expect(refreshed.token == "token-2")
    }

    /// `setUser` takes StreamCore's token provider, so the closure an app hands `StreamVideo`
    /// works here too: asked once for requests made together, and again once its token is
    /// refused.
    @Test func aTokenProviderIsAskedOnceAndAgainOnceItsTokenIsRefused() async throws {
        let backend = Backend(apiKey: "key")
        let minted = Tally()
        backend.setUser(User(id: "jlahey")) { completion in
            Task { completion(.success(UserToken(rawValue: "jlahey-\(await minted.add())"))) }
        }

        async let first = backend.headers()
        async let second = backend.headers()
        let sent = try await [first, second]
        let issued = UserToken(rawValue: "jlahey-1").rawValue
        #expect(sent.map { $0["Authorization"] } == ["Bearer \(issued)", "Bearer \(issued)"])

        #expect(backend.expireToken(sent[0], sentFor: "jlahey"))
        let renewed = UserToken(rawValue: "jlahey-2").rawValue
        #expect(try await backend.headers()["Authorization"] == "Bearer \(renewed)")
    }

    /// A provider that answers with a failure fails the request with it, and one that answers
    /// twice at once is heard once rather than crashing the app.
    @Test func aTokenProviderThatFailsOrAnswersTwiceIsHeardOnce() async throws {
        struct Refused: Error {}
        let failing = Backend(apiKey: "key")
        failing.setUser(User(id: "jlahey")) { $0(.failure(Refused())) }
        await #expect(throws: Refused.self) { try await failing.headers() }

        let twice = Backend(apiKey: "key")
        twice.setUser(User(id: "jlahey")) { completion in
            DispatchQueue.concurrentPerform(iterations: 2) { index in
                completion(.success(UserToken(rawValue: "answer-\(index)")))
            }
        }
        let sent = try #require(try await twice.headers()["Authorization"])
        #expect(["0", "1"].map { "Bearer \(UserToken(rawValue: "answer-\($0)").rawValue)" }.contains(sent))
    }

    /// A provider that returns without calling its completion, as one whose `self` is gone does,
    /// fails the request instead of leaving every request waiting for a token that never comes.
    @Test func aTokenProviderThatNeverAnswersFailsTheRequest() async throws {
        let backend = Backend(apiKey: "key")
        backend.setUser(User(id: "jlahey")) { _ in }
        let outcome = OSAllocatedUnfairLock<Result<[String: String], any Error>?>(initialState: nil)

        // In a task of its own, so a fetch that hangs fails the deadline rather than the run.
        Task {
            do {
                let headers = try await backend.headers()
                outcome.withLock { $0 = .success(headers) }
            } catch {
                outcome.withLock { $0 = .failure(error) }
            }
        }
        try await waitUntil { outcome.withLock { $0 } != nil }

        guard case .failure(AgentsError.configuration)? = outcome.withLock({ $0 }) else {
            Issue.record("\(String(describing: outcome.withLock { $0 })) does not say the provider never answered")
            return
        }
    }

    /// A provider is asked on the main queue, as Stream's own SDKs ask theirs, so one written for
    /// them, which may touch the main actor's state, is safe here too.
    @Test func aTokenProviderIsAskedOnTheMainQueue() async throws {
        let backend = Backend(apiKey: "key")
        backend.setUser(User(id: "jlahey")) { completion in
            struct OffTheMainQueue: Error {}
            completion(Thread.isMainThread ? .success(UserToken(rawValue: "jlahey")) : .failure(OffTheMainQueue()))
        }

        #expect(try await backend.headers()["Authorization"] == "Bearer \(UserToken(rawValue: "jlahey").rawValue)")
    }

    @Test func twoClientsRefreshingAtOnceFetchOneToken() async throws {
        let asked = Tally()
        let backend = Backend(apiKey: "key")
        backend.identity.set(User(id: "john")) {
            let count = await asked.add()
            // Long enough that the second refresh arrives while the first is still fetching.
            try await Task.sleep(for: .milliseconds(50))
            return "token-\(count)"
        }
        _ = try await backend.streamCredentials()

        async let chat = backend.streamCredentials(refresh: true)
        async let video = backend.streamCredentials(refresh: true)

        #expect(try await [chat.token, video.token] == ["token-2", "token-2"])
        #expect(await asked.count == 2)
    }

    /// A 401 answered for a token fetched before the one held says nothing about the one held.
    @Test func aLateRefusalOfAnOlderTokenKeepsTheOneFetchedSince() async throws {
        let asked = Tally()
        let backend = Backend(apiKey: "key")
        backend.identity.set(User(id: "john")) { "token-\(await asked.add())" }

        let first = try await backend.headers()
        #expect(backend.expireToken(first, sentFor: "john"))
        let second = try await backend.headers()
        #expect(backend.expireToken(first, sentFor: "john"))
        let third = try await backend.headers()

        #expect(second["Authorization"] == "Bearer token-2")
        #expect(third["Authorization"] == "Bearer token-2")
        #expect(await asked.count == 2)
    }

    /// Requests refused together, such as the ones in flight when a token expires, fetch one new
    /// token between them, however their answers interleave with its fetching.
    @Test func requestsRefusedTogetherFetchOneTokenBetweenThem() async throws {
        let asked = Tally()
        let gate = Gate()
        let backend = Backend(apiKey: "key")
        backend.identity.set(User(id: "john")) {
            let count = await asked.add()
            if count == 2 { await gate.pass() }
            return "token-\(count)"
        }
        let first = try await backend.headers()

        #expect(backend.expireToken(first, sentFor: "john"))
        async let retried = backend.headers()
        try await waitUntil { await gate.waiting > 0 }
        #expect(backend.expireToken(first, sentFor: "john"))
        await gate.open()
        let retry = try await retried
        let again = try await backend.headers()

        #expect(retry["Authorization"] == "Bearer token-2")
        #expect(again["Authorization"] == "Bearer token-2")
        #expect(await asked.count == 2)
    }

    @Test func refusesWithoutAStreamKeyOrAUser() async throws {
        let local = Backend(url: URL(string: "http://localhost:8080")!, customerID: "acme")
        local.setUser(User(id: "john"), token: "token")
        await #expect(throws: AgentsError.self) { try await local.streamCredentials() }

        await #expect(throws: AgentsError.self) { try await Backend(apiKey: "key").streamCredentials() }
    }

    @Test func twoSessionsAskingAtOnceShareOneClient() async throws {
        let opened = Tally()
        let backend = signedIn("john")

        async let first = backend.shared("chat", open: { credentials in
            _ = await opened.add()
            try await Task.sleep(for: .milliseconds(50))
            return Peer(credentials.user.id)
        }, disconnect: { _ in })
        async let second = backend.shared("chat", open: { credentials in
            _ = await opened.add()
            return Peer(credentials.user.id)
        }, disconnect: { _ in })

        #expect(try await first === second)
        #expect(await opened.count == 1)
    }

    @Test func aClientThatFailedToOpenIsOpenedAgain() async throws {
        let opened = Tally()
        let backend = signedIn("john")
        let open: @Sendable (StreamCredentials) async throws -> Peer = { credentials in
            if await opened.add() == 1 { throw AgentsError.unreadable("offline") }
            return Peer(credentials.user.id)
        }

        await #expect(throws: AgentsError.self) {
            try await backend.shared("chat", open: open, disconnect: { _ in })
        }
        let peer = try await backend.shared("chat", open: open, disconnect: { _ in })

        #expect(peer.user == "john")
        #expect(await opened.count == 2)
    }

    @Test func anotherUserGetsAClientOfTheirOwn() async throws {
        let backend = signedIn("john")
        let open: @Sendable (StreamCredentials) async throws -> Peer = { Peer($0.user.id) }

        let john = try await backend.shared("chat", open: open, disconnect: { _ in })
        backend.setUser(User(id: "jane"), token: "token-for-jane")
        let jane = try await backend.shared("chat", open: open, disconnect: { _ in })

        #expect(john.user == "john")
        #expect(jane.user == "jane")
    }

    @Test func theAppsOwnClientIsUsedKeptAndLeftConnected() async throws {
        let opened = Tally()
        let disconnected = Tally()
        let backend = signedIn("john")
        let mine = Peer("john")
        backend.give("chat", mine)
        let open: @Sendable (StreamCredentials) async throws -> Peer = { credentials in
            _ = await opened.add()
            return Peer(credentials.user.id)
        }
        let disconnect: @Sendable (Peer) async -> Void = { _ in _ = await disconnected.add() }

        let first = try await backend.shared("chat", open: open, disconnect: disconnect)
        backend.setUser(User(id: "john"), token: "another-token")
        let second = try await backend.shared("chat", open: open, disconnect: disconnect)
        await StreamAgents(backend: backend).disconnect()

        #expect(first === mine)
        #expect(second === mine)
        #expect(await opened.count == 0)
        #expect(await disconnected.count == 0)
    }

    /// The app's own client, as `join()` checks it, must be connected as the user set. Once
    /// nobody is set, as after signing out, one still connected can only be the last user's, and
    /// joining a call on it would act as them.
    @Test func theAppsOwnClientMustBeConnectedAsTheUserSet() throws {
        let backend = signedIn("john")
        #expect(throws: Never.self) { try backend.check("video", connectedAs: "john", opening: "call") }
        #expect(throws: AgentsError.self) { try backend.check("video", connectedAs: "jane", opening: "call") }

        backend.clearUser()

        let refused = #expect(throws: AgentsError.self) { try backend.check("video", connectedAs: "john", opening: "call") }
        guard case .configuration(let message)? = refused else {
            Issue.record("\(String(describing: refused)) does not say why")
            return
        }
        #expect(message.contains("john") && message.contains("no user is set"))
    }

    @Test func disconnectingClosesWhatWasBuiltAndTheNextSessionOpensAnew() async throws {
        let opened = Tally()
        let disconnected = Tally()
        let backend = signedIn("john")
        let open: @Sendable (StreamCredentials) async throws -> Peer = { credentials in
            _ = await opened.add()
            return Peer(credentials.user.id)
        }
        let disconnect: @Sendable (Peer) async -> Void = { _ in _ = await disconnected.add() }

        let first = try await backend.shared("chat", open: open, disconnect: disconnect)
        await StreamAgents(backend: backend).disconnect()
        let second = try await backend.shared("chat", open: open, disconnect: disconnect)

        #expect(first !== second)
        #expect(await disconnected.count == 1)
        #expect(await opened.count == 2)
    }

    @Test func signingOutDisconnectsWhatWasBuilt() async throws {
        let disconnected = Tally()
        let backend = signedIn("john")
        _ = try await backend.shared(
            "chat", open: { Peer($0.user.id) }, disconnect: { _ in _ = await disconnected.add() })

        StreamAgents(backend: backend).clearUser()

        try await waitUntil { await disconnected.count == 1 }
    }

    /// The last user's client is disconnected, and only then is the next one's opened, so two
    /// clients of a kind are never connected at once, as Stream Video warns against.
    @Test func anotherUsersClientOpensOnceTheLastUsersIsDisconnected() async throws {
        let connections = Connections()
        let backend = signedIn("john")
        let open: @Sendable (StreamCredentials) async throws -> Peer = { credentials in
            await connections.open(credentials.user.id)
            return Peer(credentials.user.id)
        }
        let disconnect: @Sendable (Peer) async -> Void = { peer in
            // A Stream client says goodbye over the network before it is disconnected.
            try? await Task.sleep(for: .milliseconds(50))
            await connections.close(peer.user)
        }
        _ = try await backend.shared("video", open: open, disconnect: disconnect)

        backend.setUser(User(id: "jane"), token: "token-for-jane")
        let jane = try await backend.shared("video", open: open, disconnect: disconnect)

        #expect(jane.user == "jane")
        #expect(await connections.overlapped == false, "jane's client opened while john's was connected")
        #expect(await connections.users == ["jane"])
    }

    @Test func aNewTokenForTheSameUserKeepsTheirClients() async throws {
        let disconnected = Tally()
        let backend = signedIn("john")
        let open: @Sendable (StreamCredentials) async throws -> Peer = { Peer($0.user.id) }
        let disconnect: @Sendable (Peer) async -> Void = { _ in _ = await disconnected.add() }

        let first = try await backend.shared("chat", open: open, disconnect: disconnect)
        backend.setUser(User(id: "john"), token: "another-token")
        let second = try await backend.shared("chat", open: open, disconnect: disconnect)
        await StreamAgents(backend: backend).disconnect()

        #expect(first === second)
        #expect(await disconnected.count == 1, "only disconnect() let it go")
    }

    private func signedIn(_ user: String) -> Backend {
        let backend = Backend(apiKey: "key")
        backend.setUser(User(id: user), token: "token-for-\(user)")
        return backend
    }
}

/// Stands in for a Stream client: something with an identity of its own, connected as a user.
private final class Peer: Sendable {
    let user: String

    init(_ user: String) {
        self.user = user
    }
}

/// Counts what it was asked to, from whichever task asks.
private actor Tally {
    private(set) var count = 0

    func add() -> Int {
        count += 1
        return count
    }
}

/// Who has a client connected, and whether one was ever opened while another was.
private actor Connections {
    private(set) var users: Set<String> = []
    private(set) var overlapped = false

    func open(_ user: String) {
        if !users.isEmpty { overlapped = true }
        users.insert(user)
    }

    func close(_ user: String) {
        users.remove(user)
    }
}

/// Holds whoever passes it until it is opened.
actor Gate {
    /// How many are held.
    private(set) var waiting = 0
    private var isOpen = false
    private var held: [CheckedContinuation<Void, Never>] = []

    func pass() async {
        guard !isOpen else { return }
        waiting += 1
        await withCheckedContinuation { held.append($0) }
    }

    func open() {
        isOpen = true
        held.forEach { $0.resume() }
        held = []
    }
}

/// Waits for `condition` to hold, for up to thirty seconds, on the caller's actor.
func waitUntil(
    isolation: isolated (any Actor)? = #isolation, _ condition: () async -> Bool
) async throws {
    let deadline = ContinuousClock.now + .seconds(30)
    while await !condition(), ContinuousClock.now < deadline {
        try await Task.sleep(for: .milliseconds(10))
    }
    try #require(await condition())
}
