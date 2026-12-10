import CryptoKit
import Foundation
import Network
import Testing
import os

@testable import StreamAgentsCore
@testable import StreamAgentsVoice

@Suite struct SessionsTests {
    @Test func anUpdateSendsOnlyWhatChangedAndReturnsTheSession() async throws {
        let server = try SessionServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let session = try await agents.agent("myagent").sessions.update("s1", title: "Renamed")

        #expect(session.id == "s1")
        #expect(session.title == "Renamed")
        let request = try await server.request()
        #expect(request.method == "PATCH")
        #expect(request.path == "/v1/agents/sessions/s1")
        #expect(request.body == ["title": .string("Renamed")])
    }

    @Test func labelsAreSentWholeAndReadBack() async throws {
        let server = try SessionServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        let custom: [String: RawJSON] = ["tier": .string("gold"), "seats": .number(3)]

        let session = try await agents.sessions.update("s1", description: "Billing", custom: custom)

        #expect(session.description == "Billing")
        #expect(session.custom == custom)
        let request = try await server.request()
        #expect(request.body == ["description": .string("Billing"), "custom": .dictionary(custom)])
    }

    /// A router's address is often written with a trailing slash. The generated client joins each
    /// path onto it as text, and the router has no route for `//v1/...`, so it is dropped.
    @Test(arguments: ["/", "//"])
    func aRouterAddressEndingInASlashReachesTheSamePaths(slash: String) async throws {
        let server = try SessionServer()
        defer { server.listener.cancel() }
        let address = try await server.url()
        let agents = StreamAgents(url: try #require(URL(string: address.absoluteString + slash)), customerID: "acme")

        _ = try await agents.sessions.get("s1")

        #expect(try await server.request().path == "/v1/agents/sessions/s1")
        #expect(agents.backend.url == address)
    }

    /// A router behind a gateway's path, such as `https://gateway.example.com/agents`, is reached
    /// under that path by a session's socket as by its requests, so the session opens watched.
    @MainActor
    @Test func aRouterBehindAPathIsWatchedUnderIt() async throws {
        let server = try RouterServer(under: "/agents")
        defer { server.listener.cancel() }
        let address = try await server.url()
        let agents = StreamAgents(
            url: try #require(URL(string: address.absoluteString + "/agents/")), customerID: "acme")

        let session = try await agents.agent("myagent").sessions.create()
        defer { Task { await session.close() } }

        #expect(session.isConnected)
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/agents/v1/agents/sessions")
        #expect(try await requests.next()?.path == "/agents/v1/agents/sessions/s1/events")
    }

    /// An id or a name that is empty, `.` or `..` names nothing, and in a path it says go nowhere
    /// or go up: behind a proxy that normalizes paths, withdrawing a tool named `..` would delete
    /// the session. Such a request is refused before it is sent.
    @MainActor
    @Test(arguments: ["", ".", ".."])
    func anIDThatNamesNothingIsRefusedBeforeItIsSent(id: String) async throws {
        let server = try SessionServer(answer: .init(status: 204, headers: [:], body: ""))
        defer { server.listener.cancel() }
        let backend = Backend(url: try await server.url(), customerID: "acme")
        let session = AgentSession(backend: backend, session: Self.s1, tools: [])

        do {
            try await StreamAgents(backend: backend).sessions.delete(id)
            Issue.record("deleting session \"\(id)\" was sent")
        } catch AgentsError.configuration(let why) {
            #expect(why.contains("names nothing"))
        }
        do {
            try await session.remove(toolNamed: id)
            Issue.record("withdrawing tool \"\(id)\" was sent")
        } catch AgentsError.configuration(let why) {
            #expect(why.contains("names nothing"))
        }
    }

    @Test func aDeleteAnsweredWithNoContentSucceeds() async throws {
        let server = try SessionServer(answer: .init(status: 204, headers: [:], body: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        try await agents.sessions.delete("s1")

        let request = try await server.request()
        #expect(request.method == "DELETE")
        #expect(request.path == "/v1/agents/sessions/s1")
    }

    @Test func aVoiceSessionAsksToStartVoiceAndIsOnItsOwnCall() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: "s1"))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent")
        options.startVoice = true

        let session = try await agents.createSession(options)

        #expect(session.callID == "s1")
        let request = try await server.request()
        #expect(request.path == "/v1/agents/sessions")
        #expect(request.body["start_voice"] == .bool(true))
        #expect(request.body["text"] == nil)
    }

    @Test func aSessionHeldInWritingSendsNoVoice() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        _ = try await agents.createSession(SessionOptions(agent: "myagent"))

        #expect(try await server.request().body["start_voice"] == nil)
    }

    @Test func aSessionSaysWhereItsSignInsGoBackTo() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent")
        options.returnURL = URL(string: "com.example.app:/connected")

        _ = try await agents.createSession(options)

        #expect(try await server.request().body["return_url"] == .string("com.example.app:/connected"))
    }

    @Test func aSessionOpensWithItsLabelsAndTheSignedInUsersMemory() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "jlahey"), token: "token")
        var options = SessionOptions(agent: "myagent")
        options.custom = ["ticket": .string("T-7")]
        options.memory = .init(filter: ["topic": "billing"])
        options.timezone = "Europe/Amsterdam"

        _ = try await agents.createSession(options)

        let body = try await server.request().body
        #expect(body["timezone"] == .string("Europe/Amsterdam"))
        #expect(body["custom"] == .dictionary(["ticket": .string("T-7")]))
        #expect(
            body["memory"]
                == .dictionary(["enabled": .bool(true), "filter": .dictionary(["topic": .string("billing")])]))
    }

    @Test func aSessionWithoutMemoryOrLabelsSendsNeither() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "jlahey"), token: "token")

        _ = try await agents.createSession(SessionOptions(agent: "myagent"))

        let body = try await server.request().body
        #expect(body["memory"] == nil)
        #expect(body["custom"] == nil)
        #expect(body["model_overwrites"] == nil)
    }

    @Test(arguments: ["Asia/Tokyo", "America/Argentina/Buenos_Aires", "UTC", "GMT"])
    func aSessionIsOpenedInTheDevicesZone(zone: String) async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        _ = try await agents.createSession(SessionOptions(agent: "myagent", deviceZone: zone))

        #expect(try await server.request().body["timezone"] == .string(zone))
    }

    @Test func theDevicesZoneIsTheSystemsOwn() {
        #expect(SessionOptions().timezone == SessionOptions.ianaZone(TimeZone.current.identifier))
        #expect(SessionOptions(agent: "myagent").timezone == SessionOptions().timezone)
    }

    @Test(arguments: ["GMT+0100", "", "Local"])
    func aDeviceZoneWithNoIANANameIsNotSent(zone: String) async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        _ = try await agents.createSession(SessionOptions(agent: "myagent", deviceZone: zone))

        #expect(try await server.request().body["timezone"] == nil)
    }

    // The router is what judges a zone the app names, so even one with no IANA name goes as it is.
    @Test(arguments: ["Europe/Amsterdam", "GMT+0100"])
    func theAppsOwnZoneIsSentOverTheDevices(zone: String) async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent", deviceZone: "Asia/Tokyo")
        options.timezone = zone

        _ = try await agents.createSession(options)

        #expect(try await server.request().body["timezone"] == .string(zone))
    }

    @Test func aSessionToldNoZoneSendsNone() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent", deviceZone: "Asia/Tokyo")
        options.timezone = nil

        _ = try await agents.createSession(options)

        #expect(try await server.request().body["timezone"] == nil)
    }

    @Test func aSessionAndEachOfItsToolsSayHowLongACallMayTakeInMilliseconds() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent")
        options.toolTimeout = 600
        options.tools = [
            AgentTool(name: "issue_refund", description: "Refund an order.", timeout: 300) { _ in "Refunded." },
            AgentTool(name: "ping", description: "Check the line.", timeout: 0.0004) { _ in "pong" },
            AgentTool(name: "lookup_order", description: "Look up an order.") { _ in "Order A-1042." },
        ]

        _ = try await agents.createSession(options)

        let body = try await server.request().body
        #expect(body["tool_timeout_ms"] == .number(600_000))
        let declared = try #require(body["tools"]?.arrayValue)
        #expect(declared.map { $0["name"] } == [.string("issue_refund"), .string("ping"), .string("lookup_order")])
        // Under a millisecond is still a time of its own, not the router's default of 0.
        #expect(declared.map { $0["timeout_ms"] } == [.number(300_000), .number(1), nil])
    }

    @Test func aSessionWithNoTimeoutsLeavesThemToTheRouter() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        let options = SessionOptions(
            agent: "myagent",
            tools: [AgentTool(name: "lookup_order", description: "Look up an order.") { _ in "Order A-1042." }])

        _ = try await agents.createSession(options)

        let body = try await server.request().body
        #expect(body["tool_timeout_ms"] == nil)
        let declared = try #require(body["tools"]?.arrayValue)
        #expect(declared.count == 1)
        #expect(declared.first?["timeout_ms"] == nil)
    }

    /// The router multiplies the session's into nanoseconds, so an `Int.max` there would come out
    /// negative and be read as its 30 seconds.
    @Test func anEndlessToolTimeoutIsTheLongestTheRouterCanCountRatherThanACrash() async throws {
        let server = try SessionServer(answer: .session(status: 201, callID: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent")
        options.toolTimeout = .infinity

        _ = try await agents.createSession(options)

        #expect(try await server.request().body["tool_timeout_ms"] == .number(Double(Int32.max)))
    }

    @Test func aForkNamesTheAgentAndWhatItChanges() async throws {
        let server = try SessionServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = ForkOptions(responseID: "r2")
        options.agent = "reviewer"
        options.custom = ["branch": .string("b")]
        options.incognito = true

        _ = try await agents.sessions.fork("s1", options)

        let request = try await server.request()
        #expect(request.path == "/v1/agents/sessions/s1/fork")
        #expect(
            request.body == [
                "agent": .string("reviewer"), "response_id": .string("r2"),
                "custom": .dictionary(["branch": .string("b")]),
                "incognito": .bool(true),
            ])
    }

    @Test func rewindingGoesBackToTheResponseNamed() async throws {
        let server = try SessionServer(answer: .init(status: 204, headers: [:], body: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        try await agents.sessions.responses("s1").rewind(to: "r2")
        try await agents.sessions.responses("s3").rewind(to: "r4")

        for (session, response) in [("s1", "r2"), ("s3", "r4")] {
            let request = try await server.request()
            #expect(request.method == "POST")
            #expect(request.path == "/v1/agents/sessions/\(session)/rewind")
            #expect(request.body == ["response_id": .string(response)])
        }
    }

    /// A tool's call and its result are tied by the `call_id` both carry, and the result says what
    /// the tool was called with and why it failed: what a screen that replays a turn's tools
    /// reads. An item that carries nothing more has an empty payload.
    @Test func aToolsCallAndResultReadWhatTheyCarry() async throws {
        let server = try SessionServer(
            answer: .init(
                status: 200, headers: ["Content-Type": "application/json"],
                body: #"""
                    {"items":[
                      {"response_id":"r1","ordinal":0,"kind":"tool_call","tool_name":"lookup_order","at":"2026-10-27T08:00:00Z",
                       "payload":{"call_id":"call_1","product":"","sdk":""}},
                      {"response_id":"r1","ordinal":1,"kind":"tool_result","tool_name":"lookup_order","text":"",
                       "at":"2026-10-27T08:00:01.25Z",
                       "payload":{"call_id":"call_1","arguments":"{\"order\":\"1042\"}","tokens":12,"error":"no such order"}},
                      {"response_id":"r1","ordinal":2,"kind":"answer","text":"I could not find it.","at":"2026-10-27T08:00:02Z"}
                    ],"has_more":false}
                    """#))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let items = try await agents.sessions.responses("s1").items(responseID: "r1").items

        #expect(items.map(\.kind) == [.toolCall, .toolResult, .answer])
        #expect(items[0].payload["call_id"] == .string("call_1"))
        #expect(items[1].payload["call_id"] == items[0].payload["call_id"])
        #expect(items[1].payload["arguments"] == .string(#"{"order":"1042"}"#))
        #expect(items[1].payload["error"] == .string("no such order"))
        #expect(items[1].at == Date(timeIntervalSince1970: 1_793_088_001.25))
        #expect(items[2].payload.isEmpty)
    }

    @Test func everyItemIsReadInOrderAndNoMoreIsAskedForAfterTheLastPage() async throws {
        let server = try SessionServer(
            answer: .init(
                status: 200, headers: ["Content-Type": "application/json"],
                body: #"""
                    {"items":[
                      {"response_id":"r1","ordinal":0,"kind":"said","text":"Hi","at":"2026-10-27T08:00:00Z"},
                      {"response_id":"r1","ordinal":1,"kind":"answer","text":"Hello","at":"2026-10-27T08:00:01Z"}
                    ],"has_more":false}
                    """#))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        var read: [String] = []
        for try await item in agents.sessions.responses("s1").unwind(responseID: "r1") {
            read.append(item.text)
        }

        #expect(read == ["Hi", "Hello"])
        let request = try await server.request()
        #expect(request.path == "/v1/agents/sessions/s1/responses/items")
        #expect(request.query.contains("response_id=r1"))
        #expect(request.query.contains("limit=200"))
    }

    /// A turn the router names none for, as in an incognito session, has an empty id. The router
    /// reads an empty `response_id` as none, so asking with it would hand back every turn of the
    /// session as that one's: it is refused instead, and the whole session's items still read.
    @Test func aTurnWithNoIdHasNoItemsOfItsOwnToRead() async throws {
        let server = try SessionServer(
            answer: .init(
                status: 200, headers: ["Content-Type": "application/json"],
                body: #"""
                    {"items":[
                      {"response_id":"r1","ordinal":0,"kind":"answer","text":"Hello","at":"2026-10-27T08:00:00Z"},
                      {"response_id":"r2","ordinal":0,"kind":"answer","text":"Goodbye","at":"2026-10-27T08:01:00Z"}
                    ],"has_more":false}
                    """#))
        defer { server.listener.cancel() }
        let responses = StreamAgents(url: try await server.url(), customerID: "acme").sessions.responses("s1")

        await #expect(throws: AgentsError.self) { try await responses.items(responseID: "") }
        do {
            _ = try await responses.items(responseID: "")
        } catch AgentsError.configuration(let why) {
            #expect(why.hasPrefix("the turn has no id"))
        }
        var unwound = responses.unwind(responseID: "").makeAsyncIterator()
        await #expect(throws: AgentsError.self) { _ = try await unwound.next() }

        #expect(try await responses.items().items.map(\.text) == ["Hello", "Goodbye"])
    }

    private static let lookup = AgentTool(name: "local_lookup", description: "Read local state") { _ in
        "local result"
    }

    /// The token a socket carries sits in the subprotocol, next to the one that names the
    /// protocol, because a browser or a phone cannot always set an Authorization header on a socket.
    @MainActor
    @Test func aSocketOffersItsTokenAsASubprotocolAndSaysWhoTheUserIs() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "jlahey"), token: "unused")

        let session = try await agents.agent("myagent").sessions.create(SessionOptions())
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        _ = try #require(try await requests.next())
        let watched = try #require(try await requests.next())
        let offered = try #require(watched.headers["sec-websocket-protocol"])
            .split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }
        #expect(offered.first == "stream-agents.v1")
        let token = try #require(offered.last?.dropFirst("stream-auth.".count))
        #expect(watched.headers["authorization"] == "Bearer \(token)")
        let parts = token.split(separator: ".", omittingEmptySubsequences: false)
        #expect(parts.count == 3 && parts[2].isEmpty, "a noauth token is unsigned")
        var payload = String(parts[1]).replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        payload += String(repeating: "=", count: (4 - payload.count % 4) % 4)
        let claims = try JSONDecoder().decode([String: String].self, from: try #require(Data(base64Encoded: payload)))
        #expect(claims == ["kind": "authenticated", "app_id": "acme", "user_id": "jlahey"])
    }

    /// A session opened is watched by the time it returns, so the router's call of one of its
    /// tools is answered with nothing more asked of the caller.
    @MainActor
    @Test func aSessionOpenedAnswersItsToolsWithoutBeingStarted() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let session = try await agents.agent("myagent").sessions.create(SessionOptions(tools: [Self.lookup]))
        defer { Task { await session.close() } }

        #expect(session.isConnected)
        var requests = server.requests.makeAsyncIterator()
        let created = try #require(try await requests.next())
        #expect(created.path == "/v1/agents/sessions")
        #expect(created.body["agent"] == .string("myagent"))
        #expect(created.body["tools"]?.arrayValue?.first?["name"] == .string("local_lookup"))
        let watched = try #require(try await requests.next())
        #expect(watched.method == "GET")
        #expect(watched.path == "/v1/agents/sessions/s1/events")
        #expect(watched.headers["x-stream-client"] == "stream-agents-swift-v\(Backend.version)")
        let answer = try JSONDecoder().decode(
            [String: RawJSON].self, from: try #require(try await server.commands.first { @Sendable _ in true }))
        #expect(answer["type"] == .string("tool_result"))
        #expect(answer["tool_call_id"] == .string("c1"))
        #expect(answer["output"] == .string("local result"))
    }

    /// Voice started or stopped on another device reaches this one as a `joined` that says
    /// whether the agent is on the call, which the session's record here never learns of. Voice
    /// started here afterwards is said by its answer, which was read after that `joined`.
    @MainActor
    @Test(arguments: [true, false])
    func voiceStartedOrStoppedElsewhereSaysWhetherTheAgentIsOnTheCall(onCall: Bool) async throws {
        let server = try RouterServer(upgrades: [
            .frames([#"{"type":"joined","at":"2026-10-02T17:00:00Z","on_call":\#(onCall)}"#], then: .open)
        ])
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        let session = try await agents.agent("myagent").sessions.create()
        defer { Task { await session.close() } }

        try await waitUntil { session.conversation.onCallReports == 1 }
        #expect(session.isOnCall == onCall)
        #expect(session.session.callID.isEmpty, "its record is as it was opened")

        try await session.startVoice()
        #expect(session.isOnCall)
    }

    /// A session opened with `watch: false` has no socket and declares no tools, so what needs
    /// the socket says how to do without it, and closing it stops it over HTTP.
    @MainActor
    @Test func aSessionOpenedUnwatchedHasNoSocketAndSaysWhatToDoInstead() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions()
        options.tools = [Self.lookup]
        options.watch = false

        let session = try await agents.agent("myagent").sessions.create(options)
        await session.start()

        #expect(!session.isConnected)
        let said = await #expect(throws: AgentsError.self) { try await session.say("One moment.") }
        let interrupted = await #expect(throws: AgentsError.self) { try await session.interrupt() }
        for error in [said, interrupted] {
            guard case .configuration(let message) = error else {
                Issue.record("\(String(describing: error)) does not say how to do without the socket")
                continue
            }
            #expect(message.contains("without watch: false"))
            #expect(message.contains("responses.create"))
        }
        await session.close()
        var requests = server.requests.makeAsyncIterator()
        let created = try #require(try await requests.next())
        #expect(created.path == "/v1/agents/sessions")
        #expect(created.body["tools"]?.arrayValue?.isEmpty ?? true, "no tool is declared that nothing here runs")
        let stopped = try #require(try await requests.next())
        #expect(stopped.method == "POST")
        #expect(stopped.path == "/v1/agents/sessions/s1/stop")
    }

    /// `chat` opens as `sessions.create` does: held in writing whatever `startVoice` says, and
    /// watched by the time it returns, so its tools are answered without anybody starting it.
    @MainActor
    @Test func aChatIsWatchedWhenItReturnsAndAnswersItsTools() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        var options = SessionOptions(agent: "myagent", tools: [Self.lookup])
        options.startVoice = true

        let session = try await agents.chat(options)
        defer { Task { await session.close() } }

        #expect(session.isConnected)
        var requests = server.requests.makeAsyncIterator()
        let created = try #require(try await requests.next())
        #expect(created.path == "/v1/agents/sessions")
        #expect(created.body["start_voice"] == nil, "a chat is held in writing")
        let answer = try JSONDecoder().decode(
            [String: RawJSON].self, from: try #require(try await server.commands.first { @Sendable _ in true }))
        #expect(answer["tool_call_id"] == .string("c1"))
        #expect(answer["output"] == .string("local result"))
    }

    /// `agents.voice` and `VoiceSession.start` take the whole of `SessionOptions`, put the agent
    /// on the call whatever `startVoice` said, and return a voice session watched as
    /// `sessions.create` returns one.
    @MainActor
    @Test(arguments: [true, false])
    func aVoiceSessionOpensWithEveryOptionAndIsWatchedWhenItReturns(throughAgents: Bool) async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "jlahey"), token: "unread")
        var options = SessionOptions(agent: "myagent", tools: [Self.lookup])
        options.title = "Trip to Lisbon"
        options.incognito = true
        options.returnURL = URL(string: "com.example.app:/connected")
        options.memory = SessionOptions.Memory()
        options.startVoice = false
        options.watch = false

        let voice =
            throughAgents
            ? try await agents.voice(options) : try await VoiceSession.start(agents: agents, options)
        defer { Task { await voice.end() } }

        #expect(voice.session.isConnected)
        #expect(voice.call == nil, "this device joins only on join()")
        var requests = server.requests.makeAsyncIterator()
        let created = try #require(try await requests.next())
        #expect(created.body["agent"] == .string("myagent"))
        #expect(created.body["start_voice"] == .bool(true))
        #expect(created.body["title"] == .string("Trip to Lisbon"))
        #expect(created.body["incognito"] == .bool(true))
        #expect(created.body["return_url"] == .string("com.example.app:/connected"))
        #expect(created.body["memory"]?["enabled"] == .bool(true))
        #expect(created.body["memory"]?["user_id"] == nil, "the router keeps a device's memories under its token's user")
        #expect(created.body["tools"]?.arrayValue?.first?["name"] == .string("local_lookup"))
    }

    /// A chat or a voice session whose socket is refused is stopped and throws, as one from
    /// `sessions.create` is, rather than returning a session nobody is watching.
    @MainActor
    @Test(arguments: [true, false])
    func aSessionOpenedIntoARefusedSocketIsStoppedAndThrows(asVoice: Bool) async throws {
        let server = try RouterServer(upgrades: [.refuse(401)])
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let refusal = await #expect(throws: AgentsError.self) {
            if asVoice {
                _ = try await agents.voice(agent: "myagent")
            } else {
                _ = try await agents.chat(agent: "myagent")
            }
        }

        guard case .http(let refused)? = refusal else {
            Issue.record("\(String(describing: refusal)) is not the refusal")
            return
        }
        #expect(refused.status == 401)
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let stopped = try #require(try await requests.next())
        #expect(stopped.method == "POST")
        #expect(stopped.path == "/v1/agents/sessions/s1/stop")
    }

    /// The session `s1` as the router opened it, held in writing.
    private static let s1 = Session(
        .init(
            agentId: "a1", callId: "", callType: "agent", createdAt: Date(), id: "s1",
            modality: .text, state: .live, text: true, userId: "jlahey"))

    /// `s1` with the agent on its call.
    private static let onCall = Session(
        .init(
            agentId: "a1", callId: "s1", callType: "agent", createdAt: Date(), id: "s1",
            modality: .voice, state: .live, text: false, userId: "jlahey"))

    /// Closed while its token is still being fetched, a session has no socket the router reads,
    /// so it is stopped over HTTP, and the socket it was about to open is never opened.
    @MainActor
    @Test func closingWhileTheTokenIsFetchedStopsTheSessionAndOpensNoSocket() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let gate = Gate()
        let backend = Backend(apiKey: "key", url: try await server.url())
        backend.identity.set(User(id: "jlahey")) {
            await gate.pass()
            return "token"
        }
        let session = AgentSession(backend: backend, session: Self.s1, tools: [])

        let starting = Task { await session.start() }
        try await waitUntil { await gate.waiting > 0 }
        let closing = Task { await session.close() }
        try await waitUntil { session.state == .ended }
        await gate.open()
        await closing.value
        await starting.value
        _ = try? await StreamAgents(backend: backend).sessions.get("s1")

        #expect(!session.isConnected)
        var requests = server.requests.makeAsyncIterator()
        let stopped = try #require(try await requests.next())
        #expect(stopped.method == "POST")
        #expect(stopped.path == "/v1/agents/sessions/s1/stop")
        let next = try #require(try await requests.next())
        #expect(next.method == "GET")
        #expect(next.path == "/v1/agents/sessions/s1", "no socket is opened once the session is closed")
    }

    /// A call's socket the router took down with it carries no close command, so closing the
    /// session stops it over HTTP: an agent on a call is held until somebody stops it.
    @MainActor
    @Test func closingAfterTheSocketStoppedForGoodStopsTheSession() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting")])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall, tools: [])

        await session.start()
        try await waitUntil { session.state == .ended }
        await session.close()

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let stopped = try #require(try await requests.next())
        #expect(stopped.method == "POST")
        #expect(stopped.path == "/v1/agents/sessions/s1/stop")
    }

    /// The router closes a socket with 1000 once its session ends, which is no failure. The close
    /// that ends a call's socket for good, the router's on its way down, is one, and says what the
    /// router said rather than what URLSession made of it.
    @MainActor
    @Test func theRouterEndingTheSessionIsNoFailureAndAnyOtherCloseSaysWhy() async throws {
        for (code, reason) in [(UInt16(1000), "the session ended"), (1012, "router restarting")] {
            let server = try RouterServer(upgrades: [.close(code, reason)])
            defer { server.listener.cancel() }
            let session = AgentSession(
                backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall, tools: [])

            await session.start()
            try await waitUntil { session.state == .ended }

            #expect(!session.isConnected)
            if code == 1000 {
                #expect(session.failure == nil, "\(String(describing: session.failure))")
            } else if case .socketClosed(let closed, let said)? = session.failure {
                #expect(closed == 1012)
                #expect(said == "router restarting")
            } else {
                Issue.record("\(String(describing: session.failure)) is not the router's close")
            }
        }
    }

    /// A refused upgrade carries the router's headers but never its body: how long it asked to be
    /// given before the socket is tried again is read with the request id.
    @MainActor
    @Test func aRefusedSocketSaysHowLongToWait() async throws {
        let server = try RouterServer(upgrades: [.refuseFor(429, retryAfter: 12)])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])

        await session.start()
        defer { Task { await session.close() } }

        guard case .http(let refused)? = session.failure else {
            Issue.record("\(String(describing: session.failure)) is not the refusal")
            return
        }
        #expect(refused.status == 429)
        #expect(refused.retryAfter == 12)
        #expect(refused.requestID == "req-9")
    }

    /// A refused socket never reads as connected, says why, and starting again follows the
    /// conversation, to a reader that was waiting for it too.
    @MainActor
    @Test func aRefusedSocketIsNeverConnectedAndStartingAgainFollowsTheConversation() async throws {
        let server = try RouterServer(upgrades: [.refuse(401)])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        let connected = OSAllocatedUnfairLock<[Bool]>(initialState: [])
        let watching = session.$isConnected.sink { value in connected.withLock { $0.append(value) } }
        defer { watching.cancel() }

        await session.start()

        #expect(!connected.withLock { $0 }.contains(true), "a refused socket was never connected")
        guard case .http(let refused)? = session.failure else {
            Issue.record("\(String(describing: session.failure)) is not the refusal")
            return
        }
        #expect(refused.status == 401)
        #expect(session.state != .ended, "nothing was followed, so nothing ended")
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }

        #expect(session.isConnected)
        #expect(session.failure == nil)
        #expect(try await events.next()?.string("id") == "c1")
    }

    /// What is asked is shown at once, and taken back when the router refused it. A gateway's
    /// 5xx, or a connection lost on the way back, may follow a turn that started, so there the
    /// question stays for its answer.
    @MainActor
    @Test(arguments: [
        (Self.refused, false),
        (SessionServer.Answer.badGateway, true),
        (SessionServer.Answer.dropped, true),
    ])
    func aQuestionTheRouterRefusedIsTakenBack(answer: SessionServer.Answer, kept: Bool) async throws {
        let server = try SessionServer(answer: answer)
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [],
            watched: false)

        await #expect(throws: (any Error).self) { _ = try await session.responses.create("Where is order 1042?") }

        #expect(try await server.request().path == "/v1/agents/sessions/s1/responses")
        #expect(session.conversation.turns.map(\.text) == (kept ? ["Where is order 1042?"] : []))
    }

    /// A question that never left the device, with nothing listening where the router should be
    /// or no user to send it as, is taken back too.
    @MainActor
    @Test func aQuestionThatNeverLeftIsTakenBack() async throws {
        let nobodyThere = Backend(url: URL(string: "http://127.0.0.1:1")!, customerID: "acme")
        let nobodySignedIn = Backend(apiKey: "key", url: URL(string: "http://127.0.0.1:1")!)
        for backend in [nobodyThere, nobodySignedIn] {
            let session = AgentSession(backend: backend, session: Self.s1, tools: [], watched: false)

            await #expect(throws: AgentsError.self) { _ = try await session.responses.create("Where is order 1042?") }

            #expect(session.conversation.turns.isEmpty)
        }
    }

    private static let refused = SessionServer.Answer(
        status: 400, headers: ["Content-Type": "application/json"],
        body: #"{"error":{"type":"invalid_request","code":"validation_failed","message":"text is too long"}}"#)

    /// Following a conversation somebody else holds fails as opening one does when its socket is
    /// refused, and leaves the session running for them.
    @MainActor
    @Test func attachingToASessionWhoseSocketIsRefusedThrowsAndLeavesItRunning() async throws {
        let server = try RouterServer(upgrades: [.refuse(403)])
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        await #expect(throws: AgentsError.self) { _ = try await agents.sessions.attach("s1") }
        _ = try await agents.sessions.get("s1")

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let next = try #require(try await requests.next())
        #expect(next.method == "GET", "the session is not stopped")
        #expect(next.path == "/v1/agents/sessions/s1")
    }

    /// A call's socket the router took down with it stops this device's tools still running, as
    /// detaching does: nothing could send what they return.
    @MainActor
    @Test func aToolStillRunningWhenTheSocketStopsForGoodIsStopped() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting")])
        defer { server.listener.cancel() }
        let stopped = OSAllocatedUnfairLock(initialState: false)
        let lookup = AgentTool(name: "local_lookup", description: "Read local state") { _ in
            do {
                try await Task.sleep(for: .seconds(60))
            } catch {
                stopped.withLock { $0 = true }
                throw error
            }
            return "slept through it"
        }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall,
            tools: [lookup])

        await session.start()
        try await waitUntil { session.state == .ended }

        try await waitUntil { stopped.withLock { $0 } }
    }

    /// A text session's socket the router closes on its way down is opened again after the last
    /// frame read, and the conversation carries on where it was: the reply finishes, and readers
    /// of the events read on, without the `resumed` a first socket starts with.
    @MainActor
    @Test func aTextSessionCarriesOnThroughARouterRestartFromItsLastFrame() async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [
                    #"{"type":"resumed","cursor":"e.0","complete":true}"#,
                    #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#,
                    #"{"type":"response_delta","turn_id":"t1","text":"Hel","cursor":"e.2"}"#,
                    #"{"type":"hearing","text":"wh"}"#,
                ], then: .close(1012, "router restarting")),
            .frames(
                [
                    #"{"type":"resumed","cursor":"e.2","complete":true}"#,
                    #"{"type":"response_delta","turn_id":"t1","text":"lo","cursor":"e.3"}"#,
                    #"{"type":"responded","turn_id":"t1","text":"Hello","cursor":"e.4"}"#,
                ], then: .open),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        var seen: [String] = []
        while let event = try await events.next() {
            seen.append(event.type)
            if event.kind == .responded { break }
        }

        #expect(seen == ["responding", "response_delta", "hearing", "resumed", "response_delta", "responded"])
        #expect(session.turns.map(\.text) == ["Hello"])
        #expect(session.turns.last?.isDone == true)
        #expect(session.isConnected)
        #expect(session.failure == nil)
        var requests = server.requests.makeAsyncIterator()
        let first = try #require(try await requests.next())
        let carried = try #require(try await requests.next())
        #expect(first.query["resumable"] == "true")
        #expect(first.query["cursor"] == nil)
        #expect(carried.path == "/v1/agents/sessions/s1/events")
        #expect(carried.query["resumable"] == "true")
        #expect(carried.query["cursor"] == "e.2", "a frame with no cursor leaves it where it was")
    }

    /// A text session's socket that drops without a word, as when the network goes, is opened
    /// again too.
    @MainActor
    @Test func aTextSessionsSocketThatDropsIsOpenedAgain() async throws {
        let server = try RouterServer(upgrades: [.drop])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        try await waitUntil { session.isConnected }
        #expect(session.failure == nil)
        #expect(session.state != .ended)
    }

    /// The router closing a text session's socket normally says the session ended, so it is not
    /// opened again, which would carry the conversation on.
    @MainActor
    @Test func aTextSessionTheRouterEndedIsNotReconnected() async throws {
        let server = try RouterServer(upgrades: [.close(1000, "the session ended")])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])

        await session.start()
        try await waitUntil { session.state == .ended }
        #expect(session.failure == nil)
        await session.close()

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "no socket was opened again")
    }

    /// A router going down takes a call with it: the agent leaves the call, and a watch on the next
    /// router would carry the conversation on in writing. So a call's socket the router closes on
    /// its way down is not opened again (`theRouterEndingTheSessionIsNoFailureAndAnyOtherCloseSaysWhy`
    /// reads the failure it leaves).
    @MainActor
    @Test func aCallsSocketTheRouterClosesOnItsWayDownIsNotOpenedAgain() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting")])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall, tools: [])

        await session.start()
        try await waitUntil { session.state == .ended }
        await session.close()

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "no socket was opened again")
    }

    /// A call goes on over Stream Video when its socket drops, as when the network changes or a
    /// node in between closes it, so the socket is opened again, asking for what it missed, and
    /// the transcript and the phone's tools carry on. It asks for the router's healthchecks too,
    /// without which one that went away without a close would never be read as gone.
    @MainActor
    @Test(arguments: [RouterServer.Upgrade.drop, .close(1011, "relay ended")])
    func aCallsSocketThatDropsIsOpenedAgain(dropped: RouterServer.Upgrade) async throws {
        let server = try RouterServer(upgrades: [dropped])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall, tools: [])

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        let first = try #require(try await requests.next())
        #expect(first.path == "/v1/agents/sessions/s1/events")
        #expect(first.query["resumable"] == "true")
        #expect(first.query["healthcheck"] == "true")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1", "the call is looked up first")
        let carried = try #require(try await requests.next())
        #expect(carried.path == "/v1/agents/sessions/s1/events")
        #expect(carried.query["resumable"] == "true")
        #expect(carried.query["healthcheck"] == "true")
        try await waitUntil { session.isConnected }
        #expect(session.failure == nil)
        #expect(session.state != .ended)
    }

    /// Signed out while the socket is away, there is nobody to open it again for: signing out
    /// detaches the session, so following stops at once rather than trying for good. Signing out
    /// is the app's doing, not a failure, so none is reported, a call's included, which would look
    /// itself up before each attempt.
    @MainActor
    @Test(.timeLimit(.minutes(1)), arguments: [false, true])
    func aSessionSignedOutWhileItsSocketIsAwayStopsTrying(onCall: Bool) async throws {
        let server = try RouterServer(upgrades: [.drop])
        defer { server.listener.cancel() }
        let backend = Backend(apiKey: "key", url: try await server.url())
        backend.setUser(User(id: "jlahey"), token: "token")
        let session = AgentSession(backend: backend, session: onCall ? Self.onCall : Self.s1, tools: [])
        session.reconnection.retries = { Waits([0.5]) }

        await session.start()
        defer { Task { await session.close() } }
        try await waitUntil { !session.isConnected }
        backend.clearUser()

        try await waitUntil { session.state == .ended }
        #expect(session.failure == nil, "signing out is no failure")
    }

    /// A call that ended while its socket was away, as when the agent left it, is not opened
    /// again: watching it would carry the conversation on in writing. It ends as one the router
    /// closed normally does, with no failure.
    @MainActor
    @Test func aCallThatEndedWhileItsSocketWasAwayIsNotCarriedOn() async throws {
        let server = try RouterServer(upgrades: [.drop], state: "ended")
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.onCall, tools: [])

        await session.start()
        try await waitUntil { session.state == .ended }
        #expect(session.failure == nil)
        await session.close()

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "no socket was opened again")
    }

    /// A reconnect the router refuses with a 4xx is refused for good: the conversation is no longer
    /// followed, says why, and ends its readers' events, and nothing is opened again.
    @MainActor
    @Test func aReconnectTheRouterRefusesStopsFollowingAndSaysWhy() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting"), .refuse(404)])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        var events = session.events().makeAsyncIterator()

        await session.start()
        try await waitUntil { session.state == .ended }

        guard case .http(let refused)? = session.failure else {
            Issue.record("\(String(describing: session.failure)) is not the refusal")
            return
        }
        #expect(refused.status == 404)
        #expect(!session.isConnected)
        #expect(try await events.next()?.string("id") == "c1")
        #expect(try await events.next() == nil)
        await session.close()
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "no socket was opened again")
    }

    /// A router that cannot take the socket back yet, a 5xx or a rate limit, is asked again.
    @MainActor
    @Test func aReconnectTheRouterCannotTakeYetIsTriedAgain() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting"), .refuse(503), .refuse(429)])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0, 0.01]) }

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        for _ in 0..<4 {
            #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        }
        try await waitUntil { session.isConnected }
        #expect(session.failure == nil)
    }

    /// A reconnect refused because the token expired is tried once more with a fresh one, which
    /// carries on. Refused again, it is refused for good.
    @MainActor
    @Test(arguments: [true, false])
    func aReconnectRefusedForAnExpiredTokenIsTriedOnceMoreWithAFreshOne(takesTheFreshOne: Bool) async throws {
        let server = try RouterServer(
            upgrades: [.close(1012, "router restarting"), .refuse(401)] + (takesTheFreshOne ? [] : [.refuse(401)]))
        defer { server.listener.cancel() }
        let backend = Backend(apiKey: "key", url: try await server.url())
        let fetched = OSAllocatedUnfairLock(initialState: 0)
        backend.identity.set(User(id: "jlahey")) {
            "tok-\(fetched.withLock { count in count += 1; return count })"
        }
        let session = AgentSession(backend: backend, session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0, 0.01]) }

        await session.start()
        var requests = server.requests.makeAsyncIterator()
        var tokens: [String?] = []
        for _ in 0..<3 {
            tokens.append(try #require(try await requests.next()).headers["authorization"])
        }

        #expect(tokens == ["Bearer tok-1", "Bearer tok-1", "Bearer tok-2"])
        if takesTheFreshOne {
            try await waitUntil { session.isConnected }
            await session.close()
        } else {
            try await waitUntil { session.state == .ended }
            guard case .http(let refused)? = session.failure else {
                Issue.record("\(String(describing: session.failure)) is not the refusal")
                return
            }
            #expect(refused.status == 401)
            await session.close()
            #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "no socket was opened again")
        }
    }

    /// A tool still running when a text session's socket drops keeps running, and what it returns
    /// while the socket is being opened again goes on the socket that carries on.
    @MainActor
    @Test func aToolFinishingWhileTheSocketIsReconnectedIsAnsweredOnTheOneThatCarriesOn() async throws {
        let server = try RouterServer(upgrades: [.drop, .refuse(503)])
        defer { server.listener.cancel() }
        let (finish, finishing) = AsyncStream<Void>.makeStream()
        let ran = OSAllocatedUnfairLock(initialState: false)
        let lookup = AgentTool(name: "local_lookup", description: "Read local state") { _ in
            ran.withLock { $0 = true }
            for await _ in finish { break }
            return "looked up"
        }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1,
            tools: [lookup])
        // Long enough for the tool to finish while nothing is open.
        session.reconnection.retries = { Waits([0, 0.3]) }

        await session.start()
        defer { Task { await session.close() } }
        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events", "the refused reconnect")
        try await waitUntil { ran.withLock { $0 } }
        finishing.yield()

        var commands = server.commands.makeAsyncIterator()
        let result = try JSONDecoder().decode(
            [String: RawJSON].self, from: try #require(try await commands.next()))
        #expect(result["type"]?.stringValue == "tool_result")
        #expect(result["tool_call_id"]?.stringValue == "c1")
        #expect(result["output"]?.stringValue == "looked up")
        #expect(session.isConnected)
    }

    /// A question the router stopped answering on its way down, which it never answers again, is
    /// asked once more under a request of its own once the socket carries on, and is not shown
    /// twice. Interrupted again, it is left as the router left it, and so is one asked too long
    /// ago to be waited on still.
    @MainActor
    @Test(arguments: [(TimeInterval(300), true), (0, false)])
    func aQuestionTheRouterInterruptedIsAskedOnceMore(within: TimeInterval, askedAgain: Bool) async throws {
        let server = try RouterServer(upgrades: [
            .frames([#"{"type":"resumed","cursor":"a.0","complete":true}"#], then: .close(1012, "router restarting")),
            .interrupted(then: .close(1012, "router restarting")),
            .interrupted(then: .close(1000, "the session ended")),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0]) }
        session.reconnection.askAgainWithin = within
        var requests = server.requests.makeAsyncIterator()
        var events = session.events().makeAsyncIterator()

        _ = try await session.responses.create("Where is order 1042?")
        await session.start()
        var markers = 0
        while let event = try await events.next() {
            if event.type == "marker" { markers += 1 }
        }
        // Ended by the router, so closing stops it over HTTP, after anything asked.
        await session.close()

        #expect(markers == 2)

        let asked = try #require(try await requests.next())
        let first = try #require(asked.body["request_id"]?.stringValue)
        #expect(try await requests.next()?.query["request_id"] == nil)
        let interrupted = try #require(try await requests.next())
        #expect(interrupted.query["request_id"] == first)
        #expect(interrupted.query["cursor"] == "a.0")
        var waitedOn = first
        if askedAgain {
            let again = try #require(try await requests.next())
            #expect(again.path == "/v1/agents/sessions/s1/responses")
            #expect(again.body["text"]?.stringValue == "Where is order 1042?")
            waitedOn = try #require(again.body["request_id"]?.stringValue)
            #expect(waitedOn != first)
        }
        let interruptedAgain = try #require(try await requests.next())
        #expect(interruptedAgain.path == "/v1/agents/sessions/s1/events")
        #expect(interruptedAgain.query["request_id"] == waitedOn)
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop", "asked once more at most")
        #expect(session.turns.filter { $0.text == "Where is order 1042?" }.count == 1)
    }

    /// A socket that stayed open long enough to have been working starts the next reconnect over
    /// from no failures, so its first attempt is at once however many came before it.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aReconnectAfterASocketThatWorkedStartsAtOnce() async throws {
        let server = try RouterServer(upgrades: [
            .frames([], then: .closesLater(0.3, 1012)), .frames([], then: .closesLater(0.3, 1012)),
            .frames([], then: .closesLater(0.3, 1012)),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        let waits = Waits([0, 3600])
        session.reconnection.retries = { waits }
        session.reconnection.steadyAfter = 0.2

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        for _ in 0..<4 {
            #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        }
        try await waitUntil { session.isConnected }
        #expect(waits.given.withLock { $0 } == [0, 0, 0])
    }

    /// A socket the router closes as soon as it opens did not work, so the waits go on growing
    /// from one reconnect to the next rather than starting over: a router that takes the socket and
    /// closes it at once is not asked again and again with no wait.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSocketClosedAsSoonAsItOpensMakesTheWaitsGrow() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting"), .close(1012, "router restarting")])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        let waits = Waits([0, 3600])
        session.reconnection.retries = { waits }

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        try await waitUntil { waits.given.withLock { $0 } == [0, 3600] }
    }

    /// A reconnected socket's `resumed` names the newest frame, and the frames it missed follow it.
    /// Dropped before they come, the next reconnect asks for them again rather than past them; one
    /// whose missed frames are gone anyway carries on from where it says.
    @MainActor
    @Test(arguments: [(true, "e.1"), (false, "f.4")])
    func aDropBeforeTheMissedFramesComeAsksForThemAgain(complete: Bool, cursor: String) async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [
                    #"{"type":"resumed","cursor":"e.0","complete":true}"#,
                    #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#,
                ], then: .close(1012, "router restarting")),
            .frames(
                [#"{"type":"resumed","cursor":"\#(complete ? "e.4" : "f.4")","complete":\#(complete)}"#],
                then: .close(1012, "router restarting")),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0]) }

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        #expect(try await requests.next()?.query["cursor"] == "e.1")
        #expect(try await requests.next()?.query["cursor"] == cursor)
    }

    /// An answer that cannot be sent, as its socket was lost, puts its call back to be answered
    /// again, unless the session closed meanwhile.
    @available(iOS 26, *)
    @MainActor
    @Test(arguments: [true, false])
    func aCallWhoseAnswerCouldNotBeSentWaitsAgainUnlessTheSessionClosed(closes: Bool) async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [#"{"type":"tool_call","id":"c7","name":"issue_refund","arguments":"{}","request_id":"m1","turn_id":"t1"}"#],
                then: .drop)
        ])
        defer { server.listener.cancel() }
        let refund = AgentTool(
            name: "issue_refund", description: "Refund an order", approval: .init(title: "Refund the order?")
        ) { (_: [String: RawJSON]) -> String in "Refunded" }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [refund])
        // The socket is lost and not opened again within the test, so the answer cannot be sent.
        session.reconnection.retries = { Waits([3600]) }
        await session.start()
        try await waitUntil { session.approvals.count == 1 && !session.isConnected }

        let deciding = Task.immediate { try await session.decide("c7", allowed: true) }
        if closes { await session.close() }
        await #expect(throws: AgentsError.self) { try await deciding.value }

        #expect(session.approvals.map(\.id) == (closes ? [] : ["c7"]))
        await session.close()
    }

    /// An answer cut off by the router ending the session does not put its call back: the ended
    /// session emptied `approvals`, and nothing could answer the call there.
    @available(iOS 26, *)
    @MainActor
    @Test func aCallAnsweredAsTheRouterEndsTheSessionDoesNotWaitAgain() async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [
                    #"{"type":"tool_call","id":"c7","name":"issue_refund","arguments":"{}","request_id":"m1","turn_id":"t1"}"#,
                    #"{"type":"marker"}"#,
                ],
                then: .close(1000, "ended"))
        ])
        defer { server.listener.cancel() }
        let refund = AgentTool(
            name: "issue_refund", description: "Refund an order", approval: .init(title: "Refund the order?")
        ) { (_: [String: RawJSON]) -> String in "Refunded" }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [refund])
        // The answer goes out after the router's last frame, so the close usually cuts it off.
        let deciding = OSAllocatedUnfairLock<Task<Void, any Error>?>(initialState: nil)
        let watching = session.on(AgentEvent.Kind(rawValue: "marker")) { _ in
            let decided = Task.immediate { try await session.decide("c7", allowed: true) }
            deciding.withLock { $0 = decided }
        }
        defer { watching.cancel() }

        await session.start()
        try await waitUntil { deciding.withLock { $0 } != nil }
        _ = try? await deciding.withLock { $0 }?.value
        try await waitUntil { session.state == .ended }

        #expect(session.approvals.isEmpty, "the ended session shows a call waiting")
    }

    /// A reconnected socket that missed frames may be talking to a router that restarted and has
    /// none of the calls waiting for the person, so they stop waiting here, and the ones it still
    /// waits on it asks about again. One that missed nothing keeps them waiting.
    @MainActor
    @Test(arguments: [(true, false, ["c7"]), (false, false, []), (false, true, ["c7"])])
    func callsWaitingForThePersonOutliveAReconnectOnlyIfTheRouterStillHasThem(
        complete: Bool, askedAgain: Bool, waiting: [String]
    ) async throws {
        let call =
            #"{"type":"tool_call","id":"c7","name":"issue_refund","arguments":"{}","request_id":"m1","turn_id":"t1","cursor":"e.1"}"#
        let server = try RouterServer(upgrades: [
            .frames([#"{"type":"resumed","cursor":"e.0","complete":true}"#, call], then: .close(1012, "router restarting")),
            .frames(
                [#"{"type":"resumed","cursor":"e.1","complete":\#(complete)}"#] + (askedAgain ? [call] : [])
                    + [#"{"type":"marker"}"#],
                then: .open),
        ])
        defer { server.listener.cancel() }
        let refund = AgentTool(
            name: "issue_refund", description: "Refund an order", approval: .init(title: "Refund the order?")
        ) { (_: [String: RawJSON]) -> String in "Refunded" }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [refund])
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        while let event = try await events.next(), event.type != "marker" {}

        #expect(session.approvals.map(\.id) == waiting)
    }

    /// A reconnect waiting out its wait goes at once when the network comes back, or the app comes
    /// back to the foreground, where another attempt is likely to get through.
    @MainActor
    @Test(arguments: [false, true])
    func aReconnectWaitingGoesAtOnceWhenTheNetworkOrTheAppComesBack(foreground: Bool) async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting"), .refuse(503)])
        defer { server.listener.cancel() }
        let network = Connectivity()
        // Not UIKit's: its notification would reach every other session waiting in the meantime.
        let app = AppState()
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0, 3600]) }
        session.reconnection.network = { network }
        session.reconnection.app = { app }

        await session.start()
        defer { Task { await session.close() } }
        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        _ = try await requests.next()
        // Said until heard: said before the wait began, there was nothing to cut short.
        try await waitUntil {
            if foreground {
                app.comesBack()
            } else {
                network.flaps()
            }
            return session.isConnected
        }
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
    }

    /// Closing while the socket is being opened again stops waiting at once, stops the session over
    /// HTTP, ends the readers' events, and lets the network go.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func closingWhileReconnectingStopsTheSession() async throws {
        let server = try RouterServer(upgrades: [.close(1012, "router restarting"), .refuse(503)])
        defer { server.listener.cancel() }
        let network = Connectivity()
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        let waits = Waits([0, 3600])
        session.reconnection.retries = { waits }
        session.reconnection.network = { network }
        var events = session.events().makeAsyncIterator()

        await session.start()
        // Waiting the hour out after the refusal.
        try await waitUntil { waits.given.withLock { $0.contains(3600) } }
        await session.close()

        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        _ = try await requests.next()

        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/stop")
        #expect(session.failure == nil)
        #expect(!session.isConnected)
        #expect(try await events.next()?.string("id") == "c1")
        #expect(try await events.next() == nil)
        try await waitUntil { network.stopped }
    }

    /// A connection that went away without a close is read on for good: nothing says it is gone.
    /// The router's healthchecks do. Three going by with nothing read, the socket is let go, the
    /// router told, and opened again after the last frame read. Healthchecks never reach `events()`.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSocketWhoseHealthchecksStopIsOpenedAgain() async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [
                    #"{"type":"resumed","cursor":"e.0","complete":true}"#, Self.healthcheck,
                    #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#, Self.healthcheck,
                ], then: .open),
            .frames([#"{"type":"resumed","cursor":"e.1","complete":true}"#, #"{"type":"marker"}"#], then: .open),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0]) }
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        var seen: [String] = []
        while let event = try await events.next() {
            seen.append(event.type)
            if event.type == "marker" { break }
        }

        #expect(seen == ["responding", "resumed", "marker"])
        #expect(session.failure == nil)
        var requests = server.requests.makeAsyncIterator()
        let first = try #require(try await requests.next())
        let carried = try #require(try await requests.next())
        #expect(first.query["healthcheck"] == "true")
        #expect(carried.query["healthcheck"] == "true")
        #expect(carried.query["cursor"] == "e.1")
        var closes = server.closes.makeAsyncIterator()
        #expect(try await closes.next() != nil, "the socket let go was left open")
    }

    /// A router from before healthchecks sends none, and a socket that has had none is not timed:
    /// quiet, it is not dead. That holds for a socket opened again onto such a router after one
    /// that sent them, as a deploy rolling back would.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSocketThatHasHadNoHealthcheckIsNotTakenForDead() async throws {
        let server = try RouterServer(upgrades: [
            .frames([#"{"type":"resumed","cursor":"e.0","complete":true}"#, Self.healthcheck], then: .close(1012, "router restarting")),
            .frames([#"{"type":"resumed","cursor":"e.0","complete":true}"#], then: .later(0.6, #"{"type":"marker"}"#)),
        ])
        defer { server.listener.cancel() }
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0]) }
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        var seen: [String] = []
        while let event = try await events.next() {
            seen.append(event.type)
            if event.type == "marker" || event.kind == .toolCall { break }
        }

        // A socket opened a third time is sent a call, not the marker.
        #expect(seen == ["resumed", "marker"], "the quiet socket was taken for dead")
    }

    /// The network going takes the socket with it, so it is let go at once rather than read on, and
    /// not tried again while the network is gone; once it is back, at once, after the last frame.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSocketIsLetGoWhenTheNetworkGoesAndOpenedAgainWhenItComesBack() async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [
                    #"{"type":"resumed","cursor":"e.0","complete":true}"#,
                    #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#,
                ], then: .open),
            .frames([#"{"type":"resumed","cursor":"e.1","complete":true}"#], then: .open),
        ])
        defer { server.listener.cancel() }
        let network = Connectivity()
        let waits = Waits([0])
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { waits }
        session.reconnection.network = { network }
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        while let event = try await events.next(), event.type != "responding" {}
        network.goes()
        try await waitUntil { !session.isConnected }
        try await waitUntil { !waits.given.withLock { $0.isEmpty } }
        // Time for an attempt that should not be made to show up, as nothing else can say it was not.
        try await Task.sleep(for: .milliseconds(300))
        let back = Date()
        network.comesBack()

        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        let carried = try #require(try await requests.next())
        #expect(carried.arrived > back, "tried while the network was gone")
        #expect(carried.query["cursor"] == "e.1")
        try await waitUntil { session.isConnected }
        #expect(session.failure == nil)
    }

    /// In the background the socket is kept for one background task, so a reply in flight can
    /// finish, and let go when its time runs out, before iOS suspends the app with it open. With
    /// no background task to be had it is let go at once. Either way it is not tried again until
    /// the app comes back, then at once, after the last frame read, and the task is over.
    @MainActor
    @Test(.timeLimit(.minutes(1)), arguments: [(true, "e.1"), (false, "e.0")])
    func aSocketOutlastsTheBackgroundOnlyForItsBackgroundTask(granted: Bool, cursor: String) async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [#"{"type":"resumed","cursor":"e.0","complete":true}"#, #"{"type":"marker"}"#],
                then: granted ? .later(0.5, #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#) : .open),
            .frames([#"{"type":"resumed","cursor":"\#(cursor)","complete":true}"#], then: .open),
        ])
        defer { server.listener.cancel() }
        let app = AppState()
        app.grants = granted
        let waits = Waits([0])
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { waits }
        session.reconnection.app = { app }
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        // Where the socket got to is read before the app goes.
        while let event = try await events.next(), event.type != "marker" {}
        app.goesToTheBackground()
        if granted {
            while let event = try await events.next(), event.type != "responding" {}
            #expect(session.isConnected)
            #expect(app.hasTask)
            app.runsOutOfTime()
        }
        try await waitUntil { !session.isConnected }
        try await waitUntil { !waits.given.withLock { $0.isEmpty } }
        // Time for an attempt that should not be made to show up, as nothing else can say it was not.
        try await Task.sleep(for: .milliseconds(300))
        let back = Date()
        app.comesBack()

        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        let carried = try #require(try await requests.next())
        #expect(carried.arrived > back, "tried in the background")
        #expect(carried.query["cursor"] == cursor)
        try await waitUntil { session.isConnected }
    }

    /// A text session moved onto a call keeps its socket in the background: the call keeps the
    /// app running, and the agent still calls its tools.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSessionOnACallKeepsItsSocketInTheBackground() async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [#"{"type":"resumed","cursor":"e.0","complete":true}"#],
                then: .later(2, #"{"type":"responding","turn_id":"t1","prompt":"hi","cursor":"e.1"}"#))
        ])
        defer { server.listener.cancel() }
        let app = AppState()
        app.grants = false
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.app = { app }
        var events = session.events().makeAsyncIterator()

        await session.start()
        defer { Task { await session.close() } }
        try await session.startVoice()
        app.goesToTheBackground()
        try await waitUntil { app.tasksAsked == 1 }

        // A socket opened again is sent a call, not the reply.
        var next = ""
        while let event = try await events.next() {
            if event.type == "responding" || event.kind == .toolCall {
                next = event.type
                break
            }
        }
        #expect(next == "responding", "the socket was let go")
        #expect(session.isConnected)
    }

    /// A background task still running is ended when the app comes back, which keeps the socket,
    /// and however the session stops being followed: one left running past its time gets the app
    /// killed.
    @MainActor
    @Test(arguments: ["back in the foreground", "closed", "detached", "ended by the router"])
    func aBackgroundTaskEndsWithTheSession(how: String) async throws {
        let server = try RouterServer(upgrades: [
            .frames(
                [#"{"type":"resumed","cursor":"e.0","complete":true}"#],
                then: how == "ended by the router" ? .closesLater(0.5, 1000) : .open)
        ])
        defer { server.listener.cancel() }
        let app = AppState()
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.app = { app }

        await session.start()
        app.goesToTheBackground()
        try await waitUntil { app.hasTask }
        switch how {
        case "back in the foreground":
            app.comesBack()
            try await waitUntil { !app.hasTask }
            #expect(session.isConnected)
        case "closed": await session.close()
        case "detached": await session.detach()
        default: try await waitUntil { session.state == .ended }
        }

        #expect(!app.hasTask)
        await session.close()
    }

    /// A first reading of no network is not believed, as when the device has none but a router
    /// on it can still be reached: only the network going holds an attempt back.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aFirstReadingOfNoNetworkHoldsNoAttemptBack() async throws {
        let server = try RouterServer(upgrades: [
            .close(1012, "router restarting"),
            .frames([#"{"type":"resumed","cursor":"e.0","complete":true}"#], then: .open),
        ])
        defer { server.listener.cancel() }
        let network = Connectivity(.unavailable)
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { Waits([0]) }
        session.reconnection.network = { network }

        await session.start()
        defer { Task { await session.close() } }

        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        try await waitUntil { session.isConnected }
    }

    /// The app going to the background while the socket is being opened again, with no time
    /// given, is not missed: the socket that opens is let go at once rather than held open through
    /// the suspension, and opened again when the app comes back.
    @MainActor
    @Test(.timeLimit(.minutes(1))) func aSocketThatOpensInTheBackgroundIsLetGo() async throws {
        let server = try RouterServer(upgrades: [
            .close(1012, "router restarting"),
            .acceptsLater(1, [#"{"type":"resumed","cursor":"e.0","complete":true}"#]),
        ])
        defer { server.listener.cancel() }
        let app = AppState()
        app.grants = false
        let waits = Waits([0])
        let session = AgentSession(
            backend: Backend(url: try await server.url(), customerID: "acme"), session: Self.s1, tools: [])
        session.reconnection.retries = { waits }
        session.reconnection.app = { app }

        await session.start()
        defer { Task { await session.close() } }
        var requests = server.requests.makeAsyncIterator()
        _ = try await requests.next()
        // The socket carrying on is asked for, and the router takes it a second later.
        _ = try await requests.next()
        app.goesToTheBackground()
        try await waitUntil { app.tasksAsked == 1 }

        // Let go: another reconnect starts, and waits for the app.
        try await waitUntil { waits.given.withLock { $0.count } == 2 }
        #expect(!session.isConnected)
        app.comesBack()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        try await waitUntil { session.isConnected }
    }

    /// The router's healthcheck as `writeHealthcheck` in sessionws.go writes it, with an interval a
    /// test can wait out.
    private static let healthcheck = #"{"type":"healthcheck","interval_ms":100}"#

    /// Attaching without starting opens no socket, so a screen can read the conversation while
    /// the router carries it on; starting it then follows the conversation.
    @MainActor
    @Test func attachingWithoutStartingOpensNoSocketUntilStarted() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let session = try await agents.sessions.attach("s1", start: false)
        _ = try await agents.sessions.get("s1")

        #expect(!session.isConnected)
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1", "no socket is opened before start")

        await session.start()
        defer { Task { await session.close() } }

        #expect(session.isConnected)
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
    }

    /// Detaching stops following the conversation and closes the socket, without stopping the
    /// session for whoever else follows it.
    @MainActor
    @Test func detachingClosesTheSocketAndLeavesTheSessionRunning() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let backend = Backend(url: try await server.url(), customerID: "acme")
        let session = AgentSession(backend: backend, session: Self.s1, tools: [])
        await session.start()
        #expect(session.isConnected)

        await session.detach()
        _ = try await StreamAgents(backend: backend).sessions.get("s1")

        #expect(!session.isConnected)
        #expect(session.state == .ended)
        let carried = try #require(try await server.closes.first { @Sendable _ in true }, "the socket is closed")
        #expect(carried.isEmpty, "nothing, such as a close command, is sent to end the session")
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let next = try #require(try await requests.next())
        #expect(next.method == "GET", "the session is not stopped")
        #expect(next.path == "/v1/agents/sessions/s1")
    }

    /// Signing out detaches every session opened as the user who signed out: its socket would go
    /// on carrying their conversation and running their tools here. The session is left running
    /// for them, so nothing stops it.
    @MainActor
    @Test func signingOutDetachesTheSessionsOpenedAsThem() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "ada"), token: "")
        let session = try await agents.sessions.create()
        #expect(session.isConnected)

        agents.clearUser()

        let carried = try #require(try await server.closes.first { @Sendable _ in true }, "the socket is closed")
        #expect(carried.isEmpty, "nothing, such as a close command, is sent to end the session")
        #expect(!session.isConnected)
        #expect(session.state == .ended)
        _ = try await agents.sessions.get("s1")
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions")
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let next = try #require(try await requests.next())
        #expect(next.method == "GET", "the session is not stopped")
        #expect(next.path == "/v1/agents/sessions/s1")
    }

    /// Another user detaches the sessions opened as the last one, as signing out does. The same
    /// user with a new token keeps theirs.
    @MainActor
    @Test func anotherUserDetachesTheLastUsersSessionsAndANewTokenKeepsThem() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        agents.setUser(User(id: "ada"), token: "first")
        let session = try await agents.sessions.create()
        defer { Task { await session.close() } }

        agents.setUser(User(id: "ada"), token: "second")
        // A detach the change started would have begun by now: both run on the main actor, in order.
        await Task { @MainActor in }.value
        #expect(session.isConnected, "the same user with a new token keeps their session")

        agents.setUser(User(id: "bob"), token: "")

        let carried = try #require(try await server.closes.first { @Sendable _ in true }, "the socket is closed")
        #expect(carried.isEmpty, "nothing is sent to end the session")
        #expect(!session.isConnected)
        #expect(session.state == .ended)
    }

    /// A session opened before any user was set, as a local router allows, is nobody's: the
    /// first user set detaches it, as another user would.
    @MainActor
    @Test func aSessionOpenedBeforeAnyUserIsDetachedByTheFirst() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")
        let session = try await agents.sessions.create()
        #expect(session.isConnected)

        agents.setUser(User(id: "ada"), token: "")

        let carried = try #require(try await server.closes.first { @Sendable _ in true }, "the socket is closed")
        #expect(carried.isEmpty, "nothing is sent to end the session")
        #expect(session.state == .ended)
    }

    /// A session released without `close()` or `detach()` closes its socket, rather than keeping
    /// it open with nothing to answer its tools, and leaves the session running, as detaching
    /// does. A reader of its events is not left waiting.
    @MainActor
    @Test func aSessionNobodyHoldsClosesItsSocketAndLeavesTheSessionRunning() async throws {
        let server = try RouterServer()
        defer { server.listener.cancel() }
        let backend = Backend(url: try await server.url(), customerID: "acme")
        weak var released: AgentSession?
        var session: AgentSession? = AgentSession(backend: backend, session: Self.s1, tools: [])
        await session?.start()
        #expect(session?.isConnected == true)
        let events = try #require(session?.events())
        released = session
        session = nil

        try await waitUntil { released == nil }
        let carried = try #require(try await server.closes.first { @Sendable _ in true }, "the socket is closed")
        #expect(carried.isEmpty, "nothing, such as a close command, is sent to end the session")
        for try await _ in events {}
        _ = try await StreamAgents(backend: backend).sessions.get("s1")
        var requests = server.requests.makeAsyncIterator()
        #expect(try await requests.next()?.path == "/v1/agents/sessions/s1/events")
        let next = try #require(try await requests.next())
        #expect(next.method == "GET", "the session is not stopped")
    }
}

@Suite struct ScheduledTasksTests {
    @Test func aTaskThatHasNotRunReadsWithItsNextOccurrences() async throws {
        let server = try SessionServer(
            answer: .init(
                status: 200, headers: ["Content-Type": "application/json"],
                body: #"""
                    {"id":"t1","user_id":"jlahey","config_id":"c1","session_id":"","title":"Stretch",
                     "instructions":"Remind them to stretch","schedule":{"at":"2026-10-28T09:00:00",
                     "repeat":"FREQ=DAILY","timezone":"Europe/Amsterdam","description":"Every day at 09:00 (Europe/Amsterdam)"},
                     "deliver_to":["conversation"],"state":"active","next_run_at":"2026-10-28T09:00:00+01:00",
                     "upcoming":["2026-10-28T09:00:00+01:00","2026-10-29T09:00:00+01:00"],"last_run_at":null,
                     "consecutive_failures":0,"created_by":"agent","created_at":"2026-10-27T08:00:00Z",
                     "updated_at":"2026-10-27T08:00:00Z"}
                    """#))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let task = try await agents.scheduledTasks.get("t1")

        #expect(task.state == .active)
        #expect(task.schedule.repeat == "FREQ=DAILY")
        #expect(task.schedule.description == "Every day at 09:00 (Europe/Amsterdam)")
        #expect(task.nextRunAt == Date(timeIntervalSince1970: 1_793_174_400))
        #expect(task.upcoming.count == 2)
        #expect(task.lastRunAt == nil)
        #expect(task.createdBy == .agent)
        #expect(try await server.request().path == "/v1/agents/scheduled-tasks/t1")
    }

    @Test func aSnoozeMovesOnlyTheNextOccurrence() async throws {
        let server = try SessionServer(answer: .init(status: 500, headers: [:], body: ""))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        _ = try? await agents.scheduledTasks.update("t1", next: .in("PT15M"))

        let request = try await server.request()
        #expect(request.method == "PATCH")
        #expect(request.path == "/v1/agents/scheduled-tasks/t1")
        #expect(request.body == ["next": .dictionary(["in": .string("PT15M")])])
    }

    @Test func aRunNotYetFinishedReadsWithoutAnEnd() async throws {
        let server = try SessionServer(
            answer: .init(
                status: 200, headers: ["Content-Type": "application/json"],
                body: #"""
                    {"items":[{"id":"run1","task_id":"t1","scheduled_for":"2026-10-28T09:00:00+01:00",
                     "trigger":"schedule","state":"running","delivered_to":"","session_id":"s1","attempts":1,
                     "started_at":"2026-10-28T08:00:01Z","finished_at":null,"error":null}],"has_more":false}
                    """#))
        defer { server.listener.cancel() }
        let agents = StreamAgents(url: try await server.url(), customerID: "acme")

        let runs = try await agents.scheduledTasks.runs("t1")

        let run = try #require(runs.items.first)
        #expect(run.state == .running)
        #expect(run.scheduledFor == Date(timeIntervalSince1970: 1_793_174_400))
        #expect(run.finishedAt == nil)
        #expect(run.error == "")
        #expect(try await server.request().path == "/v1/agents/scheduled-tasks/t1/runs")
    }
}

/// A real HTTP peer that answers one request with a session carrying what it was sent, or with
/// the answer it was given.
struct SessionServer {
    struct Request: Sendable {
        let method: String
        let path: String
        let query: String
        /// By lowercased name.
        let headers: [String: String]
        let body: [String: RawJSON]
    }

    /// What to answer instead of a session.
    struct Answer: Sendable {
        let status: Int
        let headers: [String: String]
        let body: String

        /// No answer at all: the connection closes once the request has arrived, as though it
        /// dropped on the way back.
        static let dropped = Answer(status: 0, headers: [:], body: "")

        /// A gateway's answer from in front of the router, which says nothing of whether the
        /// router did what it was asked.
        static let badGateway = Answer(
            status: 502, headers: ["Content-Type": "text/html"], body: "<html><body>502 Bad Gateway</body></html>")

        /// The session `s1`, on the call named `callID` or held in writing when it is empty.
        static func session(status: Int, callID: String) -> Answer {
            Answer(
                status: status, headers: ["Content-Type": "application/json"],
                body: #"{"id":"s1","agent_id":"a1","call_id":"\#(callID)","call_type":"agent","created_at":"2026-10-02T17:00:00Z","modality":"text","state":"live","user_id":"jlahey"}"#)
        }
    }

    let listener: NWListener
    private let addresses: AsyncThrowingStream<URL, any Error>
    private let requests: AsyncThrowingStream<Request, any Error>

    init(answer: Answer? = nil) throws {
        try self.init { _, _, _ in answer }
    }

    /// A server answering each request by its method, path and body, or with a session for
    /// a nil answer.
    init(answering: @escaping @Sendable (String, String, [String: RawJSON]) -> Answer?) throws {
        let queue = DispatchQueue(label: "session-server")
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        self.listener = listener
        let (addresses, address) = AsyncThrowingStream<URL, any Error>.makeStream()
        let (requests, request) = AsyncThrowingStream<Request, any Error>.makeStream()
        self.addresses = addresses
        self.requests = requests
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready:
                if let port = listener.port {
                    address.yield(URL(string: "http://127.0.0.1:\(port.rawValue)")!)
                    address.finish()
                }
            case .failed(let error):
                address.finish(throwing: error)
                request.finish(throwing: error)
            default: break
            }
        }
        listener.newConnectionHandler = { connection in
            connection.start(queue: queue)
            Self.read(connection, Data(), answering, request)
        }
        queue.asyncAfter(deadline: .now() + 30) {
            address.finish(
                throwing: AgentsError.unreadable("test server timed out after 30 s waiting to start listening"))
            request.finish(throwing: AgentsError.unreadable("test server timed out after 30 s waiting for a request"))
        }
        listener.start(queue: queue)
    }

    func url() async throws -> URL {
        try #require(try await addresses.first(where: { @Sendable _ in true }))
    }

    /// The next request that arrived, in the order they did.
    func request() async throws -> Request {
        try #require(try await requests.first(where: { @Sendable _ in true }))
    }

    private static func read(
        _ connection: NWConnection, _ buffer: Data,
        _ answering: @escaping @Sendable (String, String, [String: RawJSON]) -> Answer?,
        _ request: AsyncThrowingStream<Request, any Error>.Continuation
    ) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { data, _, done, error in
            var buffer = buffer
            if let data { buffer.append(data) }
            if let end = buffer.range(of: Data("\r\n\r\n".utf8)) {
                let head = String(decoding: buffer[..<end.lowerBound], as: UTF8.self)
                    .components(separatedBy: "\r\n")
                let length =
                    head.first { $0.lowercased().hasPrefix("content-length:") }
                    .flatMap { Int($0.dropFirst("content-length:".count).trimmingCharacters(in: .whitespaces)) } ?? 0
                let body = buffer[end.upperBound...]
                if body.count >= length {
                    let fields = (try? JSONDecoder().decode([String: RawJSON].self, from: body)) ?? [:]
                    let line = head[0].split(separator: " ").map(String.init)
                    let target = line[1].split(separator: "?", maxSplits: 1).map(String.init)
                    let path = target[0]
                    var headers: [String: String] = [:]
                    for field in head.dropFirst() {
                        let pair = field.split(separator: ":", maxSplits: 1)
                        guard pair.count == 2 else { continue }
                        headers[pair[0].lowercased()] = pair[1].trimmingCharacters(in: .whitespaces)
                    }
                    respond(connection, answering(line[0], path, fields) ?? session(path: path, fields: fields))
                    request.yield(
                        Request(
                            method: line[0], path: path, query: target.count > 1 ? target[1] : "",
                            headers: headers, body: fields))
                    return
                }
            }
            if let error {
                request.finish(throwing: error)
            } else if !done {
                read(connection, buffer, answering, request)
            }
        }
    }

    private static func session(path: String, fields: [String: RawJSON]) -> Answer {
        var session: [String: RawJSON] = [
            "id": .string(String(path.split(separator: "/").last ?? "")),
            "agent_id": .string("a1"), "call_id": .string(""), "call_type": .string("default"),
            "created_at": .string("2026-10-02T17:00:00Z"), "modality": .string("text"),
            "state": .string("live"), "user_id": .string("jlahey"),
        ]
        for key in ["title", "description", "custom"] {
            if let value = fields[key] { session[key] = value }
        }
        if fields["pinned"] == .bool(true) { session["pinned_at"] = .string("2026-11-11T09:30:00Z") }
        let body = (try? JSONEncoder().encode(session)) ?? Data()
        return Answer(
            status: 200, headers: ["Content-Type": "application/json"],
            body: String(decoding: body, as: UTF8.self))
    }

    private static func respond(_ connection: NWConnection, _ answer: Answer) {
        guard answer.status != 0 else { return connection.cancel() }
        let body = Data(answer.body.utf8)
        var head = "HTTP/1.1 \(answer.status) \(HTTPURLResponse.localizedString(forStatusCode: answer.status))\r\n"
        for (name, value) in answer.headers.sorted(by: { $0.key < $1.key }) {
            head += "\(name): \(value)\r\n"
        }
        head += "Content-Length: \(body.count)\r\nConnection: close\r\n\r\n"
        connection.send(
            content: Data(head.utf8) + body,
            completion: .contentProcessed { _ in connection.cancel() })
    }
}

/// Both halves of a router on one port, as a session uses them: HTTP, answered with the session
/// `s1`, and the session's socket, upgraded here by hand, which asks for one call of
/// `local_lookup` once it is open and hands over every frame sent back.
struct RouterServer {
    struct Request: Sendable {
        let method: String
        let path: String
        /// The query's items by name.
        let query: [String: String]
        /// By lowercased name.
        let headers: [String: String]
        let body: [String: RawJSON]
        /// When it arrived, to tell one made before something happened from one made after.
        var arrived = Date()
    }

    /// How an upgrade of the session's socket is answered.
    enum Upgrade: Sendable {
        /// Taken, and kept open.
        case accept
        /// Refused with this status, as the router refuses a token it does not take.
        case refuse(Int)
        /// Refused with this status, saying how many seconds to wait in `Retry-After`.
        case refuseFor(Int, retryAfter: Int)
        /// Taken, and the connection dropped once the call is sent, as a network that went away.
        case drop
        /// Taken, and closed with this code and reason once the call is sent, as the router closes
        /// a socket once its session ends.
        case close(UInt16, String)
        /// Taken, sent these frames rather than the call, then `then`.
        case frames([String], then: Then)
        /// Taken after this long, then sent these frames, and kept open.
        case acceptsLater(TimeInterval, [String])
        /// Taken by a socket carrying on, which is told some frames are gone and the question it
        /// asks after by `request_id` was interrupted, as the router tells one after a restart,
        /// then sent `{"type":"marker"}`, then `then`.
        case interrupted(then: Then)

        /// What a socket sent its frames does next.
        enum Then: Sendable {
            /// Stays open.
            case open
            /// Drops the connection, as a network that went away.
            case drop
            /// Closes with this code and reason, as the router closes one.
            case close(UInt16, String)
            /// Stays quiet this long, then sends this frame and stays open.
            case later(TimeInterval, String)
            /// Stays quiet this long, then closes with this code, as the router closes one.
            case closesLater(TimeInterval, UInt16)
        }
    }

    let listener: NWListener
    /// Every request in the order it arrived, the socket's upgrade included.
    let requests: AsyncThrowingStream<Request, any Error>
    let commands: AsyncThrowingStream<Data, any Error>
    /// Each time the session closes its socket, with a close frame or by ending the connection under
    /// it, what it sent on that socket before.
    let closes: AsyncThrowingStream<[Data], any Error>
    private let addresses: AsyncThrowingStream<URL, any Error>

    /// A server answering the socket's upgrades with `upgrades`, in order, and taking every one
    /// after them, and reading the session back in `state`. With `under`, it answers only under
    /// that path, as a router behind a gateway's path does, and anything else is a 404.
    init(upgrades: [Upgrade] = [], state: String = "live", under prefix: String = "") throws {
        let queue = DispatchQueue(label: "router-server")
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        self.listener = listener
        let (addresses, address) = AsyncThrowingStream<URL, any Error>.makeStream()
        let (requests, request) = AsyncThrowingStream<Request, any Error>.makeStream()
        let (commands, command) = AsyncThrowingStream<Data, any Error>.makeStream()
        let (closes, close) = AsyncThrowingStream<[Data], any Error>.makeStream()
        let upgrades = OSAllocatedUnfairLock(initialState: upgrades)
        @Sendable func nextUpgrade() -> Upgrade {
            upgrades.withLock { $0.isEmpty ? .accept : $0.removeFirst() }
        }
        self.addresses = addresses
        self.requests = requests
        self.commands = commands
        self.closes = closes
        listener.stateUpdateHandler = { state in
            switch state {
            case .ready:
                if let port = listener.port {
                    address.yield(URL(string: "http://127.0.0.1:\(port.rawValue)")!)
                    address.finish()
                }
            case .failed(let error):
                address.finish(throwing: error)
                request.finish(throwing: error)
                command.finish(throwing: error)
            default: break
            }
        }
        listener.newConnectionHandler = { connection in
            connection.start(queue: queue)
            Self.read(connection, Data(), state, prefix, nextUpgrade, request, command, close)
        }
        queue.asyncAfter(deadline: .now() + 30) {
            address.finish(
                throwing: AgentsError.unreadable("test server timed out after 30 s waiting to start listening"))
            request.finish(throwing: AgentsError.unreadable("test server timed out after 30 s waiting for a request"))
            command.finish(throwing: AgentsError.unreadable("test server timed out after 30 s waiting for a frame"))
            close.finish(
                throwing: AgentsError.unreadable("test server timed out after 30 s waiting for the socket to close"))
        }
        listener.start(queue: queue)
    }

    func url() async throws -> URL {
        try #require(try await addresses.first(where: { @Sendable _ in true }))
    }

    private static func read(
        _ connection: NWConnection, _ buffer: Data, _ state: String, _ prefix: String,
        _ nextUpgrade: @escaping @Sendable () -> Upgrade,
        _ request: AsyncThrowingStream<Request, any Error>.Continuation,
        _ command: AsyncThrowingStream<Data, any Error>.Continuation,
        _ close: AsyncThrowingStream<[Data], any Error>.Continuation
    ) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { data, _, done, error in
            var buffer = buffer
            if let data { buffer.append(data) }
            guard let end = buffer.range(of: Data("\r\n\r\n".utf8)) else {
                if error == nil, !done { read(connection, buffer, state, prefix, nextUpgrade, request, command, close) }
                return
            }
            let head = String(decoding: buffer[..<end.lowerBound], as: UTF8.self).components(separatedBy: "\r\n")
            var headers: [String: String] = [:]
            for field in head.dropFirst() {
                let pair = field.split(separator: ":", maxSplits: 1)
                guard pair.count == 2 else { continue }
                headers[pair[0].lowercased()] = pair[1].trimmingCharacters(in: .whitespaces)
            }
            let length = Int(headers["content-length"] ?? "") ?? 0
            let body = Data(buffer[end.upperBound...])
            guard body.count >= length else {
                if error == nil, !done { read(connection, buffer, state, prefix, nextUpgrade, request, command, close) }
                return
            }
            let line = head[0].split(separator: " ").map(String.init)
            let target = URLComponents(string: line[1])
            let path = target?.path ?? line[1]
            let query = Dictionary(
                (target?.queryItems ?? []).map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { _, last in last })
            request.yield(
                Request(
                    method: line[0], path: path, query: query, headers: headers,
                    body: (try? JSONDecoder().decode([String: RawJSON].self, from: body)) ?? [:]))
            guard path.hasPrefix(prefix + "/") else {
                let head = "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                return connection.send(
                    content: Data(head.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
            guard let key = headers["sec-websocket-key"] else {
                return respond(connection, method: line[0], path: String(path.dropFirst(prefix.count)), state: state)
            }
            switch nextUpgrade() {
            case .accept:
                upgrade(connection, key: key, command, close)
            case .refuse(let status):
                let head =
                    "HTTP/1.1 \(status) \(HTTPURLResponse.localizedString(forStatusCode: status))\r\n"
                    + "Content-Length: 0\r\nConnection: close\r\n\r\n"
                connection.send(content: Data(head.utf8), completion: .contentProcessed { _ in connection.cancel() })
            case .refuseFor(let status, let wait):
                let head =
                    "HTTP/1.1 \(status) \(HTTPURLResponse.localizedString(forStatusCode: status))\r\n"
                    + "Retry-After: \(wait)\r\nX-Request-Id: req-9\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                connection.send(content: Data(head.utf8), completion: .contentProcessed { _ in connection.cancel() })
            case .drop:
                upgrade(connection, key: key, command, close, dropping: true)
            case .close(let code, let reason):
                upgrade(connection, key: key, command, close, closing: (code, reason))
            case .frames(let frames, let then):
                upgrade(connection, key: key, command, close, frames: frames, then: then)
            case .acceptsLater(let wait, let frames):
                DispatchQueue.global().asyncAfter(deadline: .now() + wait) {
                    upgrade(connection, key: key, command, close, frames: frames)
                }
            case .interrupted(let then):
                let receipt =
                    #"{"type":"resumed","cursor":"b.0","complete":false,"command":{"request_id":"\#(query["request_id"] ?? "")","state":"interrupted","assistant_message_id":"","user_message_id":"","duplicate":false}}"#
                upgrade(connection, key: key, command, close, frames: [receipt, #"{"type":"marker"}"#], then: then)
            }
        }
    }

    /// Answers a request that is not the socket's: the session `s1` once it is created and when it
    /// is read, in `state`, a question asked of it as taken, and no content otherwise.
    private static func respond(_ connection: NWConnection, method: String, path: String, state: String) {
        let session =
            #"{"id":"s1","agent_id":"a1","call_id":"","call_type":"agent","created_at":"2026-10-02T17:00:00Z","modality":"text","state":"\#(state)","user_id":"jlahey"}"#
        let head: String
        let body: String
        switch (method, path) {
        case ("POST", "/v1/agents/sessions"):
            (head, body) = ("201 Created", session)
        case ("GET", "/v1/agents/sessions/s1"):
            (head, body) = ("200 OK", session)
        case ("POST", "/v1/agents/sessions/s1/voice"):
            (head, body) = ("200 OK", session.replacingOccurrences(of: #""call_id":"""#, with: #""call_id":"agent:s1""#))
        case ("POST", "/v1/agents/sessions/s1/responses"):
            (head, body) = (
                "202 Accepted",
                #"{"id":"r1","session_id":"s1","status":"running","created_at":"2026-10-02T17:00:00Z"}"#
            )
        default:
            (head, body) = ("204 No Content", "")
        }
        let answer =
            body.isEmpty
            ? "HTTP/1.1 \(head)\r\nConnection: close\r\n\r\n"
            : "HTTP/1.1 \(head)\r\nContent-Type: application/json\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n"
        connection.send(
            content: Data((answer + body).utf8), completion: .contentProcessed { _ in connection.cancel() })
    }

    /// Takes the socket, sends `frames`, then does what `then` says.
    private static func upgrade(
        _ connection: NWConnection, key: String, _ command: AsyncThrowingStream<Data, any Error>.Continuation,
        _ close: AsyncThrowingStream<[Data], any Error>.Continuation, frames: [String], then: Upgrade.Then
    ) {
        switch then {
        case .open:
            upgrade(connection, key: key, command, close, frames: frames)
        case .drop:
            upgrade(connection, key: key, command, close, frames: frames, dropping: true)
        case .close(let code, let reason):
            upgrade(connection, key: key, command, close, frames: frames, closing: (code, reason))
        case .later(let wait, let frame):
            upgrade(connection, key: key, command, close, frames: frames)
            DispatchQueue.global().asyncAfter(deadline: .now() + wait) {
                connection.send(content: Self.frame(0x1, Data(frame.utf8)), completion: .idempotent)
            }
        case .closesLater(let wait, let code):
            upgrade(connection, key: key, command, close, frames: frames)
            DispatchQueue.global().asyncAfter(deadline: .now() + wait) {
                connection.send(content: Self.frame(0x8, Data([UInt8(code >> 8), UInt8(code & 0xff)])), completion: .idempotent)
            }
        }
    }

    private static func upgrade(
        _ connection: NWConnection, key: String, _ command: AsyncThrowingStream<Data, any Error>.Continuation,
        _ close: AsyncThrowingStream<[Data], any Error>.Continuation,
        frames: [String] = [#"{"type":"tool_call","id":"c1","name":"local_lookup","arguments":"{}"}"#],
        dropping: Bool = false, closing: (code: UInt16, reason: String)? = nil
    ) {
        let accept = Data(Insecure.SHA1.hash(data: Data((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").utf8)))
            .base64EncodedString()
        let head =
            "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
            + "Sec-WebSocket-Accept: \(accept)\r\n\r\n"
        var sent = frames.reduce(Data(head.utf8)) { $0 + frame(0x1, Data($1.utf8)) }
        guard !dropping else {
            return connection.send(content: sent, completion: .contentProcessed { _ in connection.cancel() })
        }
        if let closing {
            sent += frame(0x8, Data([UInt8(closing.code >> 8), UInt8(closing.code & 0xff)]) + Data(closing.reason.utf8))
        }
        connection.send(content: sent, completion: .idempotent)
        listen(connection, Data(), [], command, close)
    }

    /// Reads the frames the session sends, answering its pings. `carried` is what it sent so far.
    private static func listen(
        _ connection: NWConnection, _ buffer: Data, _ carried: [Data],
        _ command: AsyncThrowingStream<Data, any Error>.Continuation,
        _ close: AsyncThrowingStream<[Data], any Error>.Continuation
    ) {
        var buffer = buffer
        var carried = carried
        while let next = nextFrame(&buffer) {
            let (opcode, payload) = next
            switch opcode {
            case 0x1, 0x2:
                carried.append(payload)
                command.yield(payload)
            case 0x9: connection.send(content: frame(0xA, payload), completion: .idempotent)
            case 0x8:
                close.yield(carried)
                return connection.cancel()
            default: break
            }
        }
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [buffer, carried] data, _, done, error in
            guard let data, error == nil else {
                // URLSession sometimes ends the connection without sending the close frame it was asked for,
                // as it does under load, so the end of the connection counts as the socket closing too.
                close.yield(carried)
                return connection.cancel()
            }
            listen(connection, buffer + data, carried, command, close)
            if done { connection.cancel() }
        }
    }

    /// A server's frame, which is never masked.
    static func frame(_ opcode: UInt8, _ payload: Data) -> Data {
        var data = Data([0x80 | opcode])
        if payload.count < 126 {
            data.append(UInt8(payload.count))
        } else {
            data.append(contentsOf: [126, UInt8(payload.count >> 8), UInt8(payload.count & 0xff)])
        }
        return data + payload
    }

    /// Takes the first whole frame off `buffer`, unmasking it, or nil while it has none.
    static func nextFrame(_ buffer: inout Data) -> (UInt8, Data)? {
        let bytes = [UInt8](buffer)
        guard bytes.count >= 2 else { return nil }
        var length = Int(bytes[1] & 0x7f)
        var offset = 2
        if length == 126 {
            guard bytes.count >= 4 else { return nil }
            length = Int(bytes[2]) << 8 | Int(bytes[3])
            offset = 4
        } else if length == 127 {
            guard bytes.count >= 10 else { return nil }
            length = bytes[2..<10].reduce(0) { $0 << 8 | Int($1) }
            offset = 10
        }
        let masked = bytes[1] & 0x80 != 0
        guard bytes.count >= offset + (masked ? 4 : 0) + length else { return nil }
        let mask = masked ? Array(bytes[offset..<offset + 4]) : [0, 0, 0, 0]
        if masked { offset += 4 }
        let payload = Data((0..<length).map { bytes[offset + $0] ^ mask[$0 % 4] })
        buffer = Data(bytes[(offset + length)...])
        return (bytes[0] & 0x0f, payload)
    }
}

/// Waits between attempts to reconnect, the last one repeated: short where StreamCore's would
/// take seconds, or an hour where a test cuts the wait short itself.
struct Waits: RetryStrategy {
    let delays: [TimeInterval]
    /// Counted where every copy counts, as StreamCore's `DefaultRetryStrategy` counts in a class,
    /// so one strategy carried from one reconnect to the next would carry its count on.
    private let failures = OSAllocatedUnfairLock(initialState: 0)
    /// Every wait handed out, shared by every copy.
    let given = OSAllocatedUnfairLock<[TimeInterval]>(initialState: [])

    init(_ delays: [TimeInterval]) {
        self.delays = delays
    }

    var consecutiveFailuresCount: Int { failures.withLock { $0 } }
    mutating func incrementConsecutiveFailures() { failures.withLock { $0 += 1 } }
    mutating func resetConsecutiveFailures() { failures.withLock { $0 = 0 } }
    func nextRetryDelay() -> TimeInterval {
        let delay = delays[min(consecutiveFailuresCount, delays.count - 1)]
        given.withLock { $0.append(delay) }
        return delay
    }
}

/// A network a test takes away and gives back, in place of the device's. It starts out there
/// unless the test says otherwise.
final class Connectivity: InternetConnectionMonitor, @unchecked Sendable {
    private let state: OSAllocatedUnfairLock<(status: InternetConnectionStatus, stopped: Bool)>

    init(_ status: InternetConnectionStatus = .available(.great)) {
        state = OSAllocatedUnfairLock(initialState: (status, false))
    }
    weak var delegate: InternetConnectionDelegate?

    var status: InternetConnectionStatus { state.withLock { $0.status } }
    /// Whether whoever watched it stopped.
    var stopped: Bool { state.withLock { $0.stopped } }

    func start() {}
    func stop() { state.withLock { $0.stopped = true } }

    /// Goes and comes back.
    func flaps() {
        goes()
        comesBack()
    }

    func goes() { say(.unavailable) }
    func comesBack() { say(.available(.great)) }

    private func say(_ status: InternetConnectionStatus) {
        state.withLock { $0.status = status }
        delegate?.internetConnectionStatusDidChange(status: status)
    }
}

/// The app going to the background and coming back, in place of UIKit's, which a test cannot
/// drive without moving every other session's app with it. iOS gives a background task unless
/// `grants` is false.
final class AppState: BackgroundTaskScheduler, @unchecked Sendable {
    private struct State {
        var grants = true
        var background: () -> Void = {}
        var foreground: () -> Void = {}
        var expiring: (@MainActor () -> Void)?
        var hasTask = false
        var tasksAsked = 0
    }

    private let lock = NSLock()
    private var state = State()

    private func locked<T>(_ body: (inout State) -> T) -> T {
        lock.lock()
        defer { lock.unlock() }
        return body(&state)
    }

    var grants: Bool {
        get { locked { $0.grants } }
        set { locked { $0.grants = newValue } }
    }

    /// Whether a background task was begun and not ended yet.
    var hasTask: Bool { locked { $0.hasTask } }
    /// How many background tasks were asked for, given or not.
    var tasksAsked: Int { locked { $0.tasksAsked } }

    var isAppActive: Bool { true }

    func beginTask(expirationHandler: (@MainActor () -> Void)?) -> Bool {
        locked {
            $0.tasksAsked += 1
            guard $0.grants else { return false }
            $0.hasTask = true
            $0.expiring = expirationHandler
            return true
        }
    }

    func endTask() {
        locked {
            $0.hasTask = false
            $0.expiring = nil
        }
    }

    func startListeningForAppStateUpdates(
        onEnteringBackground: @escaping () -> Void, onEnteringForeground: @escaping () -> Void
    ) {
        locked {
            $0.background = onEnteringBackground
            $0.foreground = onEnteringForeground
        }
    }

    func stopListeningForAppStateUpdates() {
        locked {
            $0.background = {}
            $0.foreground = {}
        }
    }

    func goesToTheBackground() { locked { $0.background }() }
    func comesBack() { locked { $0.foreground }() }

    /// The background task's time ran out, as iOS says just before it suspends the app.
    @MainActor
    func runsOutOfTime() {
        let expiring = locked { $0.expiring }
        endTask()
        expiring?()
    }
}
