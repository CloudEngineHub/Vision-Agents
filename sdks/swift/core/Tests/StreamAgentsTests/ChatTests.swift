import CryptoKit
import Foundation
import Network
import Testing
import os

@testable import StreamAgentsCore

@Suite struct ChatEventTests {
    /// Stream's v2 socket nests a message's custom data, and each attachment's, under `custom`:
    /// the router's marks and steps are read from there, as Stream Chat's own client reads them.
    @Test func aReplyReadsItsCustomDataAndStepsFromWhereStreamNestsThem() throws {
        let event = try #require(ChatEvent(Data(ChatFixtures.messageNew.utf8)))
        let message = try #require(event.message)
        let reply = AgentMessage(message, reasoning: LiveReasoning(), customData: nil)

        #expect(event.type == "message.new")
        #expect(event.cid == "messaging:swift-chat-probe-8bae6591")
        #expect(reply.role == .assistant)
        #expect(reply.isGenerating)
        #expect(reply.writtenBy == "swift-chat-probe-agent")
        #expect(reply.requestID == "req1")
        #expect(reply.turnID == "t1")
        #expect(
            reply.parts == [
                .reasoning(
                    ReplyStep.Reasoning(id: "r1", isStreaming: true, summary: nil, preview: "Thinking", durationMS: nil))
            ])
        #expect(
            reply.attachments == [
                .image(try #require(URL(string: "https://example.com/a.png")), name: "A picture"),
                .file(
                    try #require(URL(string: "https://example.com/a.pdf")), name: "A file", size: 1234,
                    mimeType: "application/pdf"),
            ])
    }

    @Test func aDeletedMessageAndAThreadReplyAreToldApart() throws {
        let soft = try #require(ChatEvent(Data(ChatFixtures.softDeleted.utf8)))
        let hard = try #require(ChatEvent(Data(ChatFixtures.hardDeleted.utf8)))
        let thread = try #require(ChatEvent(Data(ChatFixtures.threadReply.utf8)))
        let new = try #require(ChatEvent(Data(ChatFixtures.messageNew.utf8)))

        #expect(soft.message?.isDeleted == true)
        #expect(!soft.isHardDelete)
        #expect(hard.isHardDelete)
        #expect(thread.message?.isThreadReply == true)
        #expect(new.message?.isDeleted == false)
        #expect(new.message?.isThreadReply == false)
    }

    @Test func theConnectionFramesSayWhatTheyAre() throws {
        let ok = try #require(ChatEvent(Data(ChatFixtures.connectionOK.utf8)))
        let refused = try #require(ChatEvent(Data(ChatFixtures.expiredToken.utf8)))

        #expect(ok.connectionID == "6b12d024-0a92-4402-0300-000000a223f4")
        #expect(refused.failure.status == 401)
        #expect(refused.failure.code == HTTPFailure.expiredToken)
        #expect(refused.failure.message == "JWTAuth error: token is expired (exp)")
    }

    /// A type this SDK does not read still decodes, to be skipped; a frame that is no event is not
    /// read at all.
    @Test func onlyAnObjectWithATypeIsAnEvent() {
        #expect(ChatEvent(Data(#"{"type":"typing.start","cid":"messaging:c1"}"#.utf8))?.type == "typing.start")
        #expect(ChatEvent(Data("[1]".utf8)) == nil)
        #expect(ChatEvent(Data(#"{"cid":"messaging:c1"}"#.utf8)) == nil)
        #expect(ChatEvent(Data("not json".utf8)) == nil)
    }

    @Test func aRequestRefusedForAnExpiredTokenSaysSo() throws {
        let fields = try JSONDecoder().decode([String: RawJSON].self, from: Data(ChatFixtures.expiredTokenBody.utf8))
        let failure = HTTPFailure(streamChat: fields, status: 401, requestID: "req-1")

        #expect(failure.code == HTTPFailure.expiredToken)
        #expect(failure.isRefusal)
        #expect(failure.docURL == "https://getstream.io/chat/docs/api_errors_response")
        #expect(failure.requestID == "req-1")
    }

    /// A file's size is whatever its author wrote: one no Int64 holds reads as unknown rather than
    /// crashing the app of everybody in the channel.
    @Test func aFileSizeNoIntegerHoldsReadsAsUnknown() throws {
        let file: RawJSON = ["type": "file", "asset_url": "https://example.com/a.pdf", "custom": ["file_size": 1e300]]
        let message = try #require(ChannelMessage(Wire.message("m1", attachments: [file]).dictionaryValue ?? [:]))

        #expect(AgentMessage.files(of: message).map(\.size) == [0])
    }

    /// A channel query's answer as Stream sends it: its messages, oldest first, each read whole.
    @Test func aChannelQueryAnswerIsItsMessagesOldestFirst() throws {
        let page = try ChannelMessage.page(Data(ChatFixtures.query.utf8))

        #expect(page.map(\.text) == ["older 1", "older 2"])
        #expect(page.map(\.authorID) == ["swift-chat-probe", "swift-chat-probe"])
        #expect(page.allSatisfy { !$0.isDeleted && !$0.isThreadReply })
    }

    /// An answer that is no channel, such as a proxy's error page, says so rather than reading as
    /// an empty channel.
    @Test func anAnswerThatIsNotJSONIsUnreadable() {
        let refused = #expect(throws: AgentsError.self) { try ChannelMessage.page(Data("<html>".utf8)) }
        guard case .unreadable? = refused else {
            Issue.record("\(String(describing: refused)) is not unreadable")
            return
        }
    }

    @Test func aChannelIsItsTypeAndItsID() throws {
        let cid = try ChannelID("agent:conversation-1")

        #expect(cid.type == "agent")
        #expect(cid.id == "conversation-1")
        #expect(cid.rawValue == "agent:conversation-1")
        for wrong in ["", "agent", ":conversation-1", "agent:", "agent:..", "..:conversation-1"] {
            #expect(throws: AgentsError.self, "\(wrong)") { try ChannelID(wrong) }
        }
    }
}

@Suite struct ChannelStateTests {
    @Test func aPageShorterThanAskedForIsTheWholeChannel() {
        var state = ChannelState()
        state.load(latest: [Wire.held("m1"), Wire.held("m2")], limit: 3)

        #expect(state.messages.map(\.id) == ["m1", "m2"])
        #expect(state.hasLoadedAllPrevious)
    }

    @Test func olderPagesComeBeforeTheOldestHeldUntilOneIsShort() {
        var state = ChannelState()
        state.load(latest: ["m4", "m5", "m6"].map(Wire.held), limit: 3)
        #expect(!state.hasLoadedAllPrevious)

        let first = state.load(older: ["m1", "m2", "m3"].map(Wire.held), before: "m4", limit: 3)
        #expect(first)
        #expect(!state.hasLoadedAllPrevious)
        // One already held, as a page that overlaps, is not shown twice.
        let second = state.load(older: ["m0", "m1"].map(Wire.held), before: "m1", limit: 3)
        #expect(second)

        #expect(state.messages.map(\.id) == ["m0", "m1", "m2", "m3", "m4", "m5", "m6"])
        #expect(state.hasLoadedAllPrevious)
    }

    /// The channel was read again meanwhile, so the page no longer comes before what is held and
    /// would leave a hole in it.
    @Test func anOlderPageThatNoLongerComesBeforeTheOldestIsNotTaken() {
        var state = ChannelState()
        state.load(latest: ["m4", "m5", "m6"].map(Wire.held), limit: 3)
        state.load(latest: ["m10", "m11", "m12"].map(Wire.held), limit: 3)

        let taken = state.load(older: ["m1", "m2", "m3"].map(Wire.held), before: "m4", limit: 3)
        #expect(!taken)
        #expect(state.messages.map(\.id) == ["m10", "m11", "m12"])
    }

    /// A socket that opened again reads the newest page: from the first message it holds on, the
    /// page is the channel now, so what came meanwhile is added, what changed is replaced, and
    /// what was deleted for good meanwhile goes. What was loaded before it stays.
    @Test func theNewestPageReadAgainKeepsWhatCameBeforeItAndTakesWhatChanged() {
        var state = ChannelState()
        state.load(latest: ["m3", "m4", "m5"].map(Wire.held), limit: 3)
        _ = state.load(older: ["m1", "m2"].map(Wire.held), before: "m3", limit: 3)

        state.load(latest: [Wire.held("m3"), Wire.held("m4", text: "edited"), Wire.held("m6")], limit: 3)

        #expect(state.messages.map(\.id) == ["m1", "m2", "m3", "m4", "m6"])
        #expect(state.messages.first { $0.id == "m4" }?.text == "edited")
        #expect(state.hasLoadedAllPrevious)
    }

    /// More than a page came while the socket was away: there is no telling what lies between,
    /// so the channel starts over from the page, with older ones to load.
    @Test func aNewestPageThatHoldsNothingKnownStartsOver() {
        var state = ChannelState()
        state.load(latest: [Wire.held("m1")], limit: 3)

        state.load(latest: ["m7", "m8", "m9"].map(Wire.held), limit: 3)

        #expect(state.messages.map(\.id) == ["m7", "m8", "m9"])
        #expect(!state.hasLoadedAllPrevious)
    }

    @Test func eventsAddReplaceAndRemoveMessages() throws {
        var state = ChannelState()
        state.load(latest: [Wire.held("m1"), Wire.held("m2")], limit: 25)

        let changes = try [
            Wire.event("message.new", Wire.message("m3")),
            Wire.event("message.new", Wire.message("m1", text: "again")),
            Wire.event("message.updated", Wire.message("m2", text: "edited")),
            Wire.event("message.deleted", Wire.message("m3", deleted: true), hard: true),
            Wire.event("message.deleted", Wire.message("m1", deleted: true)),
        ].map { state.apply(try Wire.read($0)) }

        #expect(changes == [true, true, true, true, true])
        #expect(state.messages.map(\.id) == ["m1", "m2"])
        #expect(state.messages.map(\.isDeleted) == [true, false])
        #expect(state.messages[1].text == "edited")
    }

    @Test func whatTheChannelDoesNotShowChangesNothing() throws {
        var state = ChannelState()
        state.load(latest: [Wire.held("m1")], limit: 25)

        let changes = try [
            Wire.event("message.new", Wire.message("t1", parent: "m1")),
            Wire.event("message.updated", Wire.message("unknown")),
            Wire.event("message.deleted", Wire.message("unknown"), hard: true),
            Wire.event("reaction.new", Wire.message("m1", text: "with a reaction")),
            #"{"type":"typing.start","cid":"messaging:c1"}"#,
        ].map { state.apply(try Wire.read($0)) }

        #expect(changes == [false, false, false, false, false])
        #expect(state.messages.map(\.id) == ["m1"])
        #expect(state.messages[0].text == "")
    }

    /// Every update carries the next window of a reply's thinking, the reply's own message or not.
    @Test func anUpdateCarriesTheRepliesThinking() throws {
        var state = ChannelState()
        let changed = state.apply(try #require(ChatEvent(Data(ChatFixtures.messageUpdated.utf8))))

        #expect(changed)
        #expect(state.reasoning[message: "probe-d4d47371", step: "r1"] == "Looking up the order")
        #expect(state.messages.isEmpty, "an update for a message not held does not add it")
    }

    /// A message older than what the watch read of it, as an update that came while the channel
    /// was read and is already in what was read, does not undo it, nor bring back one deleted
    /// since. A newer one replaces it, and from then on events replace it in the order they come,
    /// which is Stream's, whatever their timestamps say.
    @Test func aMessageOlderThanWhatTheWatchReadDoesNotUndoIt() throws {
        var state = ChannelState()
        state.load(
            latest: [
                Wire.message("reply", text: "Order 1042 shipped", custom: ["generating": false], updated: 1_796_861_005_000_000_000),
                Wire.message("gone", deleted: true, updated: 1_796_861_004_000_000_000),
            ].compactMap { $0.dictionaryValue.flatMap(ChannelMessage.init) },
            limit: 25)

        let stale = try [
            Wire.event(
                "message.updated",
                Wire.message("reply", text: "Order", custom: ["generating": true], updated: 1_796_861_004_900_000_000)),
            Wire.event("message.new", Wire.message("reply", updated: 1_796_861_004_800_000_000)),
            Wire.event("message.updated", Wire.message("gone", text: "back", updated: 1_796_861_005_000_000_000)),
        ].map { state.apply(try Wire.read($0)) }

        #expect(stale == [false, false, false])
        #expect(state.messages.map(\.text) == ["Order 1042 shipped", ""])
        #expect(state.messages.map(\.isDeleted) == [false, true])

        let newer = try Wire.read(
            Wire.event("message.updated", Wire.message("reply", text: "Order 1042 arrived", updated: 1_796_861_006_000_000_000)))
        let applied = state.apply(newer)
        #expect(applied)
        #expect(state.messages.first?.text == "Order 1042 arrived")

        let next = try Wire.read(
            Wire.event("message.updated", Wire.message("reply", text: "Order 1042 arrived today", updated: 1_796_861_005_500_000_000)))
        let appliedNext = state.apply(next)
        #expect(appliedNext)
        #expect(state.messages.first?.text == "Order 1042 arrived today")
    }
}

@MainActor
@Suite(.serialized) struct ChatConnectionTests {
    /// The token goes in the socket's first frame, never in its address, and Stream is told who
    /// the user is there too.
    @Test func theTokenGoesInTheFirstFrameAndNeverInTheAddress() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        let upgrade = try #require(server.upgrades.first)
        #expect(upgrade.path == "/api/v2/connect")
        #expect(upgrade.query == ["api_key": "key", "stream-auth-type": "jwt"])
        #expect(upgrade.headers["authorization"] == nil)
        #expect(upgrade.headers["x-stream-client"] == Backend.client)
        let auth = try #require(server.auths.first)
        #expect(auth["token"] == "token-1")
        #expect(auth["products"] == ["chat"])
        #expect(auth["user_details"] == ["id": "jlahey", "name": "Jim"])
        #expect(connection.connectionID == "conn-1")
    }

    /// A socket Stream answers stays open, and says it is there with a health check every
    /// interval, which Stream reads as the client being alive.
    @Test func anAnsweredSocketStaysOpenAndSaysItIsAlive() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend, health: ChatSocket.Health(every: 0.6, answerWithin: 0.5))
        defer { Task { await connection.disconnect() } }

        try await waitUntil { server.clientFrames.count >= 3 }

        #expect(server.clientFrames.allSatisfy { $0 == #"[{"type":"health.check","client_id":"conn-1"}]"# })
        #expect(server.upgrades.count == 1)
        #expect(connection.connectionID == "conn-1")
    }

    /// A socket Stream stopped answering is let go, rather than read on forever, and opened again.
    @Test func aSocketStreamStopsAnsweringIsLetGoAndOpenedAgain() async throws {
        let server = try ChatServer(answersHealthChecks: false)
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend, health: ChatSocket.Health(every: 0.3, answerWithin: 0.15))
        defer { Task { await connection.disconnect() } }

        try await waitUntil { connection.connectionID.map { $0 != "conn-1" } ?? false }

        #expect(server.hungUp >= 1)
        #expect(server.auths.allSatisfy { $0["token"] == "token-1" })
    }

    @Test func anExpiredTokenIsRenewedOnceAndTheSocketOpens() async throws {
        let server = try ChatServer(answers: [.refuse(code: 40, status: 401)])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        #expect(server.auths.map { $0["token"] } == ["token-1", "token-2"])
        #expect(connection.connectionID == "conn-2")
    }

    /// A token that expired while the socket was open is renewed once the socket opens again.
    @Test func aTokenThatExpiredMeanwhileIsRenewedWhenTheSocketOpensAgain() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        server.expire("token-1")
        server.drop()

        try await waitUntil { connection.connectionID == "conn-3" }
        #expect(server.auths.map { $0["token"] } == ["token-1", "token-1", "token-2"])
    }

    /// The app could not give a fresh token, as with no network: the expired one is not taken
    /// for a token refused for good, nor sent again, and a fresh one is asked for on the next
    /// attempt.
    @Test func aTokenTheAppCouldNotRenewIsAskedForAgainOnTheNextAttempt() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server, failing: [2])
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        server.expire("token-1")
        server.drop()

        try await waitUntil { connection.connectionID.map { $0 != "conn-1" } ?? false }
        #expect(server.auths.map { $0["token"] } == ["token-1", "token-1", "token-3"])
        #expect(connection.failure == nil)
    }

    /// The network going lets the socket go at once, rather than reading on a connection nothing
    /// comes over, and the socket opens again once it is back. Waiting for it meanwhile ends when
    /// the waiter is cancelled, as a screen that went away is.
    @Test func theNetworkGoingLetsTheSocketGoUntilItComesBack() async throws {
        let server = try ChatServer()
        let network = Connectivity()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend, network: network)
        defer { Task { await connection.disconnect() } }

        network.goes()
        try await waitUntil { server.hungUp == 1 && connection.connectionID == nil }
        let waiter = Task { try await connection.connected() }
        waiter.cancel()
        await #expect(throws: CancellationError.self) { try await waiter.value }

        network.comesBack()
        try await waitUntil { connection.connectionID == "conn-2" }
    }

    /// A socket opened again that Stream refuses for good leaves the connection failed, saying
    /// why, until a channel next asks for it, which opens it again.
    @Test func aConnectionRefusedForGoodOpensAgainWhenAChannelNextAsks() async throws {
        let server = try ChatServer(answers: [.connect, .refuse(code: 43, status: 401)])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        server.drop()
        try await waitUntil { connection.failure != nil }
        guard case .http(let failure)? = connection.failure else {
            Issue.record("\(String(describing: connection.failure)) is not Stream's refusal")
            return
        }
        #expect(failure.code == "43")
        #expect(server.auths.count == 2)

        #expect(try await connection.connected() == "conn-3")
        #expect(connection.failure == nil)
    }

    /// An upgrade Stream answers with an HTTP error, as for a key it does not know, fails with
    /// its status rather than reading as a lost connection.
    @Test func aRefusedUpgradeSaysWhatStreamAnswered() async throws {
        let server = try ChatServer(refusesUpgrades: 401)
        let backend = try await Wire.backend(server)

        let refused = await #expect(throws: AgentsError.self) { try await Wire.connect(backend) }

        guard case .http(let failure)? = refused else {
            Issue.record("\(String(describing: refused)) is not the refused upgrade")
            return
        }
        #expect(failure.status == 401)
        #expect(server.auths.isEmpty)
    }

    /// A token Stream refuses for good, such as one signed with another secret, is not tried
    /// again: a token from the same provider would be refused the same way.
    @Test func aTokenRefusedForGoodIsNotTriedAgain() async throws {
        let server = try ChatServer(answers: [.refuse(code: 43, status: 401)])
        let backend = try await Wire.backend(server)

        let refused = await #expect(throws: AgentsError.self) { try await Wire.connect(backend) }

        guard case .http(let failure)? = refused else {
            Issue.record("\(String(describing: refused)) is not Stream's refusal")
            return
        }
        #expect(failure.code == "43")
        #expect(server.auths.map { $0["token"] } == ["token-1"])
    }

    /// A token Stream refused for good is never sent again: a connection it left failed opens
    /// again with the token the app gives next, whether asked for one or handed one by `setUser`
    /// for the same user.
    @Test func aConnectionRefusedForGoodOpensAgainWithTheTokenTheAppGivesNext() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }

        server.revoke("token-1")
        server.drop()
        try await waitUntil { connection.failure != nil }
        #expect(try await connection.connected() == "conn-3")
        #expect(server.auths.last?["token"] == "token-2")

        server.revoke("token-2")
        server.drop()
        try await waitUntil { connection.failure != nil }
        backend.identity.set(User(id: "jlahey", name: "Jim")) { "token-fresh" }
        #expect(try await connection.connected() == "conn-5")
        #expect(server.auths.last?["token"] == "token-fresh")
    }

    /// A connection disconnected while the app gives it a token opens nothing once it has one: a
    /// socket opened then would go on reading, and checking Stream's health, for nobody.
    @Test func aConnectionDisconnectedWhileTheAppGivesATokenOpensNoSocket() async throws {
        let server = try ChatServer()
        let (released, release) = AsyncStream<Void>.makeStream()
        let asked = OSAllocatedUnfairLock(initialState: false)
        let backend = try await Wire.backend(server) { ask in
            guard ask == 2 else { return }
            asked.withLock { $0 = true }
            for await _ in released { break }
        }
        let connection = try await Wire.connect(backend)
        server.revoke("token-1")
        server.drop()
        try await waitUntil { connection.failure != nil }
        let reopening = Task { try await connection.connected() }
        try await waitUntil { asked.withLock { $0 } }

        await connection.disconnect()
        let upgrades = server.upgrades.count
        release.yield()

        await #expect(throws: AgentsError.self) { try await reopening.value }
        #expect(server.upgrades.count == upgrades)
    }

    /// A socket closed while Stream has not answered its upgrade says it was closed, rather than
    /// reading as the network failing, and goes no further.
    @Test func aSocketClosedWhileItsUpgradeIsAnsweredSaysItWasClosed() async throws {
        let server = try ChatServer(holdsUpgrades: true)
        var address = try #require(URLComponents(url: try await server.url(), resolvingAgainstBaseURL: false))
        address.scheme = "ws"
        address.path = "/api/v2/connect"
        let socket = ChatSocket(url: try #require(address.url), headers: [:], urlSession: Backend(apiKey: "key").urlSession)
        let opening = Task { try await socket.open(auth: Data("{}".utf8)) }
        try await waitUntil { server.upgrades.count == 1 }

        await socket.close()

        let thrown = await #expect(throws: AgentsError.self) { try await opening.value }
        guard case .socketClosed(let code, _)? = thrown else {
            Issue.record("\(String(describing: thrown)) is not the close")
            return
        }
        #expect(code == 1000)
        #expect(server.auths.isEmpty)
    }

    @Test func disconnectingClosesTheSocketAndEndsWhatFollowsIt() async throws {
        let server = try ChatServer()
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        let (_, signals) = connection.subscribe()

        await connection.disconnect()

        for await _ in signals {}
        try await waitUntil { server.hungUp == 1 }
        await #expect(throws: AgentsError.self) { try await connection.connected() }
        #expect(connection.connectionID == nil)
    }
}

@MainActor
@Suite(.serialized) struct ChatChannelTests {
    /// The channel is watched over the connection's socket, with the user's token, and shows its
    /// newest messages and every change to them after, not another channel's.
    @Test func aChannelIsWatchedOverTheSocketAndFollowsItsOwnChanges() async throws {
        let server = try ChatServer(page: [Wire.message("m1"), Wire.message("m2")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)

        try await channel.start()
        server.send(Wire.event("message.new", Wire.message("other"), cid: "messaging:c2"))
        server.send(Wire.event("message.new", Wire.message("m3")))

        try await waitUntil { channel.state.messages.map(\.id) == ["m1", "m2", "m3"] }
        let query = try #require(server.requests.first)
        #expect(query.method == "POST")
        #expect(query.path == "/api/v2/chat/channels/messaging/c1/query")
        #expect(query.query == ["api_key": "key", "connection_id": "conn-1"])
        #expect(query.headers["authorization"] == "token-1")
        #expect(query.headers["stream-auth-type"] == "jwt")
        #expect(query.body["watch"] == true)
        #expect(query.body["messages"] == ["limit": 25])
        #expect(channel.state.hasLoadedAllPrevious)
    }

    /// An update Stream sends while it answers the watch, after reading what it answers with, is
    /// not undone by that answer.
    @Test func anUpdateThatArrivesWhileTheWatchIsAnsweredIsNotUndoneByIt() async throws {
        let server = try ChatServer()
        server.answerQueries { [weak server] _ in
            server?.send(Wire.event("message.updated", Wire.message("m1", text: "edited")))
            return (201, Wire.page([Wire.message("m1", text: "first")]), 0.3)
        }
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)

        try await channel.start()

        try await waitUntil { channel.state.messages.first?.text == "edited" }
        #expect(channel.state.messages.map(\.id) == ["m1"])
    }

    /// A watch is its socket's: once the socket opened again, the channel is watched with it and
    /// read again, so what came and went while it was away shows.
    @Test func aChannelIsWatchedAgainWhenItsSocketOpensAgain() async throws {
        let server = try ChatServer(page: [Wire.message("m1"), Wire.message("m2")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel.start()

        server.page = [Wire.message("m1"), Wire.message("m3")]
        server.drop()

        try await waitUntil { channel.state.messages.map(\.id) == ["m1", "m3"] }
        #expect(server.requests.map { $0.query["connection_id"] } == ["conn-1", "conn-2"])
    }

    @Test func aQueryRefusedForAnExpiredTokenIsAskedAgainWithAFreshOne() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        server.answerQueries { [weak server] request in
            guard request.headers["authorization"] == "token-1" else {
                return (201, Wire.page(server?.page ?? []), 0)
            }
            return (401, ChatFixtures.expiredTokenBody, 0)
        }
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)

        try await channel.start()

        #expect(server.requests.map { $0.headers["authorization"] } == ["token-1", "token-2"])
        #expect(channel.state.messages.map(\.id) == ["m1"])
    }

    /// A truncated channel starts over from what it holds now.
    @Test func aTruncatedChannelStartsOverFromWhatItHoldsNow() async throws {
        let server = try ChatServer(page: [Wire.message("m1"), Wire.message("m2")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel.start()

        server.page = [Wire.message("m3")]
        server.send(Wire.json(["type": "channel.truncated", "cid": "messaging:c1"]))

        try await waitUntil { channel.state.messages.map(\.id) == ["m3"] }
        #expect(server.requests.map { $0.query["connection_id"] } == ["conn-1", "conn-1"])
    }

    /// Watching again after the socket opened again is asked again when Stream fails it, until
    /// it is watched.
    @Test func aWatchStreamFailsAfterTheSocketOpensAgainIsAskedAgain() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel.start()
        let failures = OSAllocatedUnfairLock(initialState: 1)
        server.answerQueries { _ in
            let failing = failures.withLock { left in
                defer { left -= 1 }
                return left > 0
            }
            return failing
                ? (500, #"{"StatusCode":500,"code":-1,"message":"something went wrong"}"#, 0)
                : (201, Wire.page([Wire.message("m1"), Wire.message("m2")]), 0)
        }

        server.drop()

        try await waitUntil { channel.state.messages.map(\.id) == ["m1", "m2"] }
        #expect(server.requests.map { $0.query["connection_id"] } == ["conn-1", "conn-2", "conn-2"])
    }

    /// A channel nobody holds any more is let go while Stream fails it, rather than asking Stream
    /// to watch it for as long as the socket stays open.
    @Test func aChannelNobodyHoldsIsLetGoWhileStreamFailsIt() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        var channel: ChatChannel? = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel?.start()
        server.answerQueries { _ in (500, #"{"StatusCode":500,"code":-1,"message":"something went wrong"}"#, 0) }
        server.drop()
        try await waitUntil { server.requests.count >= 3 }

        weak let released = channel
        channel = nil

        try await waitUntil { released == nil }
    }

    /// A channel waiting to ask Stream again, after Stream failed to watch it, is watched at once
    /// over a socket that opens meanwhile, rather than once the wait is over.
    @Test func aSocketThatOpensWhileTheChannelWaitsToAskAgainIsWatchedAtOnce() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let waits = Waits([0, 60])
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection, retries: waits)
        try await channel.start()
        server.answerQueries { _ in (500, #"{"StatusCode":500,"code":-1,"message":"something went wrong"}"#, 0) }

        server.drop()
        try await waitUntil { waits.given.withLock { $0 } == [0, 60] }
        server.page = [Wire.message("m1"), Wire.message("m2")]
        server.answerQueries { [weak server] _ in (201, Wire.page(server?.page ?? []), 0) }
        server.drop()

        try await waitUntil { channel.state.messages.map(\.id) == ["m1", "m2"] }
        #expect(server.requests.last?.query["connection_id"] == "conn-3")
    }

    /// A channel truncated again while it waits to be read again, after Stream failed that, is
    /// read again then, rather than once the wait is over.
    @Test func aChannelTruncatedAgainWhileItWaitsToBeReadIsReadThen() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let waits = Waits([60])
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection, retries: waits)
        try await channel.start()
        server.answerQueries { _ in (500, #"{"StatusCode":500,"code":-1,"message":"something went wrong"}"#, 0) }

        server.send(Wire.json(["type": "channel.truncated", "cid": "messaging:c1"]))
        try await waitUntil { waits.given.withLock { $0 } == [60] }
        server.page = [Wire.message("m2")]
        server.answerQueries { [weak server] _ in (201, Wire.page(server?.page ?? []), 0) }
        server.send(Wire.json(["type": "channel.truncated", "cid": "messaging:c1"]))

        try await waitUntil { channel.state.messages.map(\.id) == ["m2"] }
    }

    /// A channel opened again over a socket that opened since does not wait for the stop sent
    /// over the socket before, which cannot touch its watch.
    @Test func aChannelOpenedAgainOverANewSocketDoesNotWaitForTheOldOnesStop() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        server.answerQueries { [weak server] request in
            (201, Wire.page(server?.page ?? []), request.path.hasSuffix("/stop-watching") ? 3 : 0)
        }
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        var left: ChatChannel? = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await left?.start()
        left = nil
        try await waitUntil { server.requests.contains { $0.path.hasSuffix("/stop-watching") } }
        server.drop()
        try await waitUntil { connection.connectionID == "conn-2" }

        let reopened = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await reopened.start()

        #expect(!server.answered.contains { $0.path.hasSuffix("/stop-watching") })
        #expect(server.watching("conn-2") == ["messaging:c1"])
    }

    /// The last channel following a channel to go stops watching it, so Stream stops sending its
    /// events over the socket. One another channel still follows stays watched.
    @Test func theLastChannelFollowingAChannelToGoStopsWatchingIt() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        var first: ChatChannel? = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        var second: ChatChannel? = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        var other: ChatChannel? = ChatChannel(try ChannelID("messaging:c2"), on: connection)
        try await first?.start()
        try await second?.start()
        try await other?.start()
        #expect(server.watching("conn-1") == ["messaging:c1", "messaging:c2"])

        first = nil
        other = nil
        try await waitUntil { server.watching("conn-1") == ["messaging:c1"] }
        second = nil
        try await waitUntil { server.watching("conn-1").isEmpty }

        let stops = server.requests.filter { $0.path.hasSuffix("/stop-watching") }
        #expect(stops.map(\.path).sorted() == ["/api/v2/chat/channels/messaging/c1/stop-watching", "/api/v2/chat/channels/messaging/c2/stop-watching"])
        #expect(stops.allSatisfy { $0.query == ["api_key": "key", "connection_id": "conn-1"] })
        #expect(stops.allSatisfy { $0.headers["authorization"] == "token-1" })
    }

    /// A channel opened again while the stop of one that went is on its way is watched only once
    /// Stream took the stop, which taken after the watch would leave it unwatched.
    @Test func aChannelOpenedAgainIsWatchedOnceTheStopBeforeItWasTaken() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        server.answerQueries { [weak server] request in
            (201, Wire.page(server?.page ?? []), request.path.hasSuffix("/stop-watching") ? 0.5 : 0)
        }
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        var left: ChatChannel? = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await left?.start()
        left = nil
        try await waitUntil { server.requests.contains { $0.path.hasSuffix("/stop-watching") } }

        let reopened = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await reopened.start()

        try await waitUntil { server.answered.contains { $0.path.hasSuffix("/stop-watching") } }
        #expect(server.watching("conn-1") == ["messaging:c1"])
        #expect(reopened.state.messages.map(\.id) == ["m1"])
    }

    /// A channel says why it stopped following Stream: its connection was refused for good, or
    /// Stream refused to watch it again. It follows again, and says nothing, once the connection
    /// opens again for another channel.
    @Test func aChannelSaysWhyItStoppedFollowingAndFollowsAgainOnceItCan() async throws {
        let server = try ChatServer(page: [Wire.message("m1")])
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel.start()

        server.revoke("token-1")
        server.drop()
        try await waitUntil { channel.failure != nil }
        guard case .http(let refused)? = channel.failure else {
            Issue.record("\(String(describing: channel.failure)) is not Stream's refusal")
            return
        }
        #expect(refused.code == "43")

        server.page = [Wire.message("m1"), Wire.message("m2")]
        let other = ChatChannel(try ChannelID("messaging:c2"), on: connection)
        try await other.start()
        try await waitUntil { channel.failure == nil && channel.state.messages.map(\.id) == ["m1", "m2"] }

        server.answerQueries { _ in
            (403, #"{"StatusCode":403,"code":17,"message":"ReadChannel is not allowed"}"#, 0)
        }
        server.drop()
        try await waitUntil { channel.failure != nil }
        guard case .http(let forbidden)? = channel.failure else {
            Issue.record("\(String(describing: channel.failure)) is not Stream's refusal")
            return
        }
        #expect(forbidden.status == 403)
    }

    @Test func olderMessagesAreAskedForBeforeTheOldestHeld() async throws {
        let newest = (26...50).map { Wire.message("m\($0)") }
        let server = try ChatServer(page: newest)
        server.answerQueries { request in
            guard request.query["connection_id"] == nil else { return (201, Wire.page(newest), 0) }
            return (201, Wire.page([Wire.message("m24"), Wire.message("m25")]), 0)
        }
        let backend = try await Wire.backend(server)
        let connection = try await Wire.connect(backend)
        defer { Task { await connection.disconnect() } }
        let channel = ChatChannel(try ChannelID("messaging:c1"), on: connection)
        try await channel.start()
        #expect(!channel.state.hasLoadedAllPrevious)

        try await channel.loadOlderMessages()

        let older = try #require(server.requests.last)
        #expect(older.body["watch"] == false)
        #expect(older.body["messages"] == ["limit": 25, "id_lt": "m26"])
        #expect(channel.state.messages.map(\.id) == ["m24", "m25"] + (26...50).map { "m\($0)" })
        #expect(channel.state.hasLoadedAllPrevious)
    }
}

@MainActor
@Suite(.serialized) struct MessageFeedChatTests {
    /// What a session's feed shows comes off its channel: each message as the router wrote it,
    /// a reply's thinking from its live updates, and none deleted or shadow banned. Another user set disconnects
    /// the connection it was read over.
    @Test func aSessionsFeedShowsItsChannelAndAnotherUserDisconnectsIt() async throws {
        let reply = Wire.message(
            "reply", text: "", author: "vision-agent",
            custom: ["ai_generated": true, "generating": true],
            attachments: [["type": "ai_reasoning", "custom": ["id": "r1", "status": "streaming", "preview": "Look"]]])
        let server = try ChatServer(page: [
            Wire.message("question", text: "Where is my order?", author: "jlahey"), reply,
            Wire.message("gone", deleted: true), Wire.message("muted", author: "banned", shadowed: true),
        ])
        let backend = try await Wire.backend(server)
        let session = AgentSession(
            backend: backend,
            session: Session(
                .init(
                    agentId: "a1", callId: "", callType: "default", conversationId: "messaging:c1",
                    createdAt: Date(timeIntervalSince1970: 0), id: "s1", modality: .text, projectId: "p1",
                    state: .live, userId: "vision-agent")),
            tools: [], watched: false)
        let feed = try await MessageFeed(session)
        var shown: [AgentMessage] = []
        var older = true
        feed.observe { messages, hasOlder in
            shown = messages
            older = hasOlder
        }
        #expect(shown.map(\.id) == ["question", "reply"])
        #expect(shown.map(\.role) == [.user, .assistant])
        #expect(!older)

        server.send(
            Wire.event(
                "message.updated",
                Wire.message(
                    "reply", author: "vision-agent",
                    custom: [
                        "ai_generated": true, "generating": true,
                        "reasoning": ["id": "r1", "offset": 0, "text": "Looking up order 1042"],
                    ],
                    attachments: [["type": "ai_reasoning", "custom": ["id": "r1", "status": "streaming", "preview": "Look"]]])))

        try await waitUntil {
            guard case .reasoning(let step)? = shown.last?.parts.first else { return false }
            return shown.last?.reasoningText(for: step) == "Looking up order 1042"
        }

        backend.setUser(User(id: "jane"), token: "token-jane")
        try await waitUntil { server.hungUp == 1 }
    }

    /// A conversation whose chat Stream refused for good shows as failed rather than standing
    /// still, and `retry()` opens it again, with the token the app gives next.
    @Test func aChatStreamRefusedForGoodShowsAsFailedAndRetryOpensItAgain() async throws {
        let server = try ChatServer(page: [Wire.message("question", text: "Where is my order?", author: "jlahey")])
        let backend = try await Wire.backend(server)
        let session = AgentSession(
            backend: backend,
            session: Session(
                .init(
                    agentId: "a1", callId: "", callType: "default", conversationId: "messaging:c1",
                    createdAt: Date(timeIntervalSince1970: 0), id: "s1", modality: .text, projectId: "p1",
                    state: .live, userId: "vision-agent")),
            tools: [], watched: false)
        let state = AgentSessionState.fromSession(session)
        defer {
            Task {
                await state.close()
                await backend.disconnectStream()
            }
        }
        try await waitUntil { state.connection == .ready && state.messages.map(\.id) == ["question"] }

        server.revoke("token-1")
        server.drop()
        try await waitUntil { state.connection.failedDetails != nil }

        state.retry()
        try await waitUntil { state.connection == .ready }
        server.send(Wire.event("message.new", Wire.message("answer", text: "It shipped.")))
        try await waitUntil { state.messages.map(\.id) == ["question", "answer"] }
        #expect(server.auths.last?["token"] == "token-2")
    }
}

/// How the tests write what Stream Chat sends, in the shape its v2 API sends it.
enum Wire {
    /// A message as Stream writes it, custom data and each attachment's under `custom`.
    static func message(
        _ id: String, text: String = "", author: String = "vision-agent", custom: [String: RawJSON] = [:],
        attachments: [RawJSON] = [], parent: String? = nil, deleted: Bool = false, shadowed: Bool = false,
        updated: Double? = nil
    ) -> RawJSON {
        var message: [String: RawJSON] = [
            "id": .string(id), "text": .string(text), "type": deleted ? "deleted" : "regular",
            "user": ["id": .string(author)], "attachments": .array(attachments), "custom": .dictionary(custom),
            "cid": "messaging:c1", "created_at": 1_796_861_004_789_309_000, "shadowed": .bool(shadowed),
        ]
        if let parent { message["parent_id"] = .string(parent) }
        if deleted { message["deleted_at"] = 1_796_861_010_916_609_000 }
        if let updated { message["updated_at"] = .number(updated) }
        return .dictionary(message)
    }

    /// A message the channel holds.
    static func held(_ id: String) -> ChannelMessage { held(id, text: "") }

    static func held(_ id: String, text: String) -> ChannelMessage {
        ChannelMessage(message(id, text: text).dictionaryValue ?? [:])!
    }

    static func event(_ type: String, _ message: RawJSON, cid: String = "messaging:c1", hard: Bool = false) -> String {
        json([
            "type": .string(type), "cid": .string(cid), "message": message, "hard_delete": .bool(hard),
            "created_at": 1_796_861_004_979_156_000,
        ])
    }

    /// A channel query's answer holding `messages`.
    static func page(_ messages: [RawJSON]) -> String {
        json(["channel": ["cid": "messaging:c1"], "messages": .array(messages), "duration": "1.00ms"])
    }

    static func read(_ frame: String) throws -> ChatEvent {
        try #require(ChatEvent(Data(frame.utf8)))
    }

    static func json(_ fields: [String: RawJSON]) -> String {
        String(decoding: (try? JSONEncoder().encode(fields)) ?? Data(), as: UTF8.self)
    }

    /// A backend acting for jlahey on `server`, whose tokens count up from `token-1` each time
    /// one is asked for. The asks numbered in `failing` fail, as an app with no network does, and
    /// each ask waits for `asking`, handed its number, before it is answered.
    static func backend(
        _ server: ChatServer, failing: Set<Int> = [], asking: @escaping @Sendable (Int) async -> Void = { _ in }
    ) async throws -> Backend {
        var backend = Backend(apiKey: "key")
        backend.chatURL = try await server.url()
        let minted = OSAllocatedUnfairLock(initialState: 0)
        backend.identity.set(User(id: "jlahey", name: "Jim")) {
            let ask = minted.withLock { $0 += 1; return $0 }
            await asking(ask)
            if failing.contains(ask) { throw URLError(.notConnectedToInternet) }
            return "token-\(ask)"
        }
        return backend
    }

    /// A connection that reconnects at once, on `network` and an app that stays. Its health
    /// checks are Stream's own, so only a test of them meets one.
    static func connect(
        _ backend: Backend, network: Connectivity = Connectivity(), health: ChatSocket.Health = ChatSocket.Health()
    ) async throws -> ChatConnection {
        var reconnection = Reconnection()
        reconnection.retries = { Waits([0.05]) }
        reconnection.network = { network }
        reconnection.app = { AppState() }
        return try await ChatConnection.open(
            backend, try await backend.streamCredentials(), reconnection: reconnection, health: health)
    }
}

/// A Stream Chat a test drives, on 127.0.0.1: its v2 socket and its channel query.
///
/// Each socket's first frame is taken as its auth and answered as `answers` says, and then with
/// `connection.ok`, naming it `conn-N`, unless its token expired or was revoked. A frame the client
/// sends after it is answered with a health check, unless the server was made not to. A channel
/// query is answered with `page`, unless the test answers queries itself. Which channels each
/// connection watches changes as a watch or a stop-watching is answered, as Stream's does.
final class ChatServer: Sendable {
    struct Request: Sendable {
        let method: String
        let path: String
        let query: [String: String]
        /// By lowercased name.
        let headers: [String: String]
        let body: [String: RawJSON]
    }

    /// How a socket's auth frame is answered.
    enum Answer: Sendable {
        case connect
        /// With a `connection.error` saying Stream's `code`, then a close, as Stream refuses one.
        case refuse(code: Int, status: Int)
    }

    typealias Queries = @Sendable (Request) -> (status: Int, body: String, after: TimeInterval)

    private struct State {
        var answers: [Answer]
        var answersHealthChecks: Bool
        var refusesUpgrades: Int?
        var holdsUpgrades: Bool
        /// The code each token is refused with.
        var refused: [String: Int] = [:]
        var page: [RawJSON]
        var queries: Queries?
        var upgrades: [Request] = []
        var auths: [[String: RawJSON]] = []
        var clientFrames: [String] = []
        var requests: [Request] = []
        /// The requests answered, in the order they were.
        var answered: [Request] = []
        /// The channels each connection watches, by its id.
        var watching: [String: Set<String>] = [:]
        /// The sockets connected, newest last.
        var sockets: [NWConnection] = []
        var hungUp = 0
    }

    let listener: NWListener
    private let addresses: AsyncThrowingStream<URL, any Error>
    private let state: OSAllocatedUnfairLock<State>
    private let queue = DispatchQueue(label: "chat-server")

    /// `refusesUpgrades` answers every upgrade with that status rather than taking it, and
    /// `holdsUpgrades` answers none.
    init(
        answers: [Answer] = [], answersHealthChecks: Bool = true, refusesUpgrades: Int? = nil,
        holdsUpgrades: Bool = false, page: [RawJSON] = []
    ) throws {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        listener = try NWListener(using: parameters)
        state = OSAllocatedUnfairLock(
            initialState: State(
                answers: answers, answersHealthChecks: answersHealthChecks, refusesUpgrades: refusesUpgrades,
                holdsUpgrades: holdsUpgrades, page: page))
        let (addresses, address) = AsyncThrowingStream<URL, any Error>.makeStream()
        self.addresses = addresses
        listener.stateUpdateHandler = { [listener] state in
            switch state {
            case .ready:
                if let port = listener.port {
                    address.yield(URL(string: "http://127.0.0.1:\(port.rawValue)")!)
                    address.finish()
                }
            case .failed(let error):
                address.finish(throwing: error)
            default: break
            }
        }
        listener.newConnectionHandler = { [weak self, queue] connection in
            connection.start(queue: queue)
            self?.read(connection, Data())
            queue.asyncAfter(deadline: .now() + 30) { connection.cancel() }
        }
        queue.asyncAfter(deadline: .now() + 30) {
            address.finish(throwing: AgentsError.unreadable("test server timed out after 30 s waiting to start listening"))
        }
        listener.start(queue: queue)
    }

    deinit {
        listener.cancel()
        for socket in state.withLock({ $0.sockets }) {
            socket.cancel()
        }
    }

    func url() async throws -> URL {
        try #require(try await addresses.first(where: { @Sendable _ in true }))
    }

    var upgrades: [Request] { state.withLock { $0.upgrades } }
    var auths: [[String: RawJSON]] { state.withLock { $0.auths } }
    /// What the client sent after its auth frames, in order.
    var clientFrames: [String] { state.withLock { $0.clientFrames } }
    var requests: [Request] { state.withLock { $0.requests } }
    var answered: [Request] { state.withLock { $0.answered } }
    /// How many sockets the client closed, or whose connection it ended.
    var hungUp: Int { state.withLock { $0.hungUp } }

    /// What a watch query is answered with.
    var page: [RawJSON] {
        get { state.withLock { $0.page } }
        set { state.withLock { $0.page = newValue } }
    }

    /// The channels connection `id` watches.
    func watching(_ id: String) -> Set<String> {
        state.withLock { $0.watching[id] ?? [] }
    }

    /// Refuses `token` from here on, as Stream refuses one that expired.
    func expire(_ token: String) {
        state.withLock { $0.refused[token] = 40 }
    }

    /// Refuses `token` for good from here on, as Stream refuses one signed with another secret.
    func revoke(_ token: String) {
        state.withLock { $0.refused[token] = 43 }
    }

    /// Answers channel queries with `answer`'s status and body, after its wait.
    func answerQueries(_ answer: @escaping Queries) {
        state.withLock { $0.queries = answer }
    }

    /// Sends `frame` over the newest socket.
    func send(_ frame: String) {
        state.withLock { $0.sockets.last }?.send(content: RouterServer.frame(0x1, Data(frame.utf8)), completion: .idempotent)
    }

    /// Ends the newest socket's connection without a close, as a network that went away.
    func drop() {
        state.withLock { $0.sockets.popLast() }?.cancel()
    }

    private func read(_ connection: NWConnection, _ buffer: Data) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [weak self] data, _, done, error in
            guard let self else { return }
            var buffer = buffer
            if let data { buffer.append(data) }
            guard let end = buffer.range(of: Data("\r\n\r\n".utf8)) else {
                if error == nil, !done { self.read(connection, buffer) }
                return
            }
            let head = String(decoding: buffer[..<end.lowerBound], as: UTF8.self).components(separatedBy: "\r\n")
            var headers: [String: String] = [:]
            for field in head.dropFirst() {
                let pair = field.split(separator: ":", maxSplits: 1)
                guard pair.count == 2 else { continue }
                headers[pair[0].lowercased()] = pair[1].trimmingCharacters(in: .whitespaces)
            }
            let body = Data(buffer[end.upperBound...])
            guard body.count >= Int(headers["content-length"] ?? "") ?? 0 else {
                if error == nil, !done { self.read(connection, buffer) }
                return
            }
            let line = head[0].split(separator: " ").map(String.init)
            let target = URLComponents(string: line[1])
            let request = Request(
                method: line[0], path: target?.path ?? line[1],
                query: Dictionary(
                    (target?.queryItems ?? []).map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { _, last in last }),
                headers: headers, body: (try? JSONDecoder().decode([String: RawJSON].self, from: body)) ?? [:])
            if let key = headers["sec-websocket-key"] {
                let (refused, held) = self.state.withLock {
                    $0.upgrades.append(request)
                    return ($0.refusesUpgrades, $0.holdsUpgrades)
                }
                if let refused {
                    self.refuse(connection, status: refused)
                } else if !held {
                    self.upgrade(connection, key: key)
                }
            } else {
                self.respond(connection, to: request)
            }
        }
    }

    private func respond(_ connection: NWConnection, to request: Request) {
        let (queries, page) = state.withLock {
            $0.requests.append(request)
            return ($0.queries, $0.page)
        }
        let (status, body, after) = queries?(request) ?? (201, Wire.page(page), 0)
        let answer =
            "HTTP/1.1 \(status) \(HTTPURLResponse.localizedString(forStatusCode: status))\r\n"
            + "Content-Type: application/json\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n" + body
        queue.asyncAfter(deadline: .now() + after) { [weak self] in
            if (200..<300).contains(status) {
                self?.watch(as: request)
            }
            self?.state.withLock { $0.answered.append(request) }
            connection.send(content: Data(answer.utf8), completion: .contentProcessed { _ in connection.cancel() })
        }
    }

    /// What a channel request answered changes of what its connection watches.
    private func watch(as request: Request) {
        let parts = request.path.split(separator: "/").map(String.init)
        guard parts.count == 7, parts[2] == "chat", let connection = request.query["connection_id"] else { return }
        let cid = "\(parts[4]):\(parts[5])"
        state.withLock {
            switch parts[6] {
            case "query" where request.body["watch"] == true: $0.watching[connection, default: []].insert(cid)
            case "stop-watching": $0.watching[connection]?.remove(cid)
            default: break
            }
        }
    }

    private func refuse(_ connection: NWConnection, status: Int) {
        let body = #"{"StatusCode":\#(status),"code":2,"message":"api key not valid"}"#
        let answer =
            "HTTP/1.1 \(status) \(HTTPURLResponse.localizedString(forStatusCode: status))\r\n"
            + "Content-Type: application/json\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n" + body
        connection.send(content: Data(answer.utf8), completion: .contentProcessed { _ in connection.cancel() })
    }

    private func upgrade(_ connection: NWConnection, key: String) {
        let accept = Data(Insecure.SHA1.hash(data: Data((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").utf8)))
            .base64EncodedString()
        let head =
            "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
            + "Sec-WebSocket-Accept: \(accept)\r\n\r\n"
        connection.send(content: Data(head.utf8), completion: .idempotent)
        listen(connection, Data(), authed: false)
    }

    /// Reads the client's frames: its auth first, which is answered, then health checks.
    private func listen(_ connection: NWConnection, _ buffer: Data, authed: Bool) {
        var buffer = buffer
        var authed = authed
        while let (opcode, payload) = RouterServer.nextFrame(&buffer) {
            switch opcode {
            case 0x1, 0x2:
                if authed {
                    let answers = state.withLock {
                        $0.clientFrames.append(String(decoding: payload, as: UTF8.self))
                        return $0.answersHealthChecks
                    }
                    if answers {
                        connection.send(
                            content: RouterServer.frame(0x1, Data(ChatFixtures.healthCheck.utf8)), completion: .idempotent)
                    }
                    continue
                }
                let auth = (try? JSONDecoder().decode([String: RawJSON].self, from: payload)) ?? [:]
                let answer = state.withLock {
                    $0.auths.append(auth)
                    let answer = $0.answers.isEmpty ? .connect : $0.answers.removeFirst()
                    guard case .string(let token)? = auth["token"], let code = $0.refused[token] else { return answer }
                    return .refuse(code: code, status: 401)
                }
                switch answer {
                case .connect:
                    let id = state.withLock {
                        $0.sockets.append(connection)
                        return "conn-\($0.auths.count)"
                    }
                    let ok = #"{"type":"connection.ok","created_at":1796861003653826585,"connection_id":"\#(id)","me":{"id":"jlahey"}}"#
                    connection.send(content: RouterServer.frame(0x1, Data(ok.utf8)), completion: .idempotent)
                    authed = true
                case .refuse(let code, let status):
                    let error =
                        #"{"type":"connection.error","connection_id":"","error":{"code":\#(code),"message":"JWTAuth error","StatusCode":\#(status),"more_info":""}}"#
                    connection.send(
                        content: RouterServer.frame(0x1, Data(error.utf8)) + RouterServer.frame(0x8, Data([0x03, 0xE8])),
                        completion: .contentProcessed { _ in connection.cancel() })
                    return
                }
            case 0x8:
                hangUp(connection)
                return
            default: break
            }
        }
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { [weak self, buffer, authed] data, _, done, error in
            guard let self else { return }
            guard let data, error == nil else { return self.hangUp(connection) }
            self.listen(connection, buffer + data, authed: authed)
            if done { self.hangUp(connection) }
        }
    }

    private func hangUp(_ connection: NWConnection) {
        let open = state.withLock { state in
            guard let index = state.sockets.firstIndex(where: { $0 === connection }) else { return false }
            state.sockets.remove(at: index)
            state.hungUp += 1
            return true
        }
        if open { connection.cancel() }
    }
}
