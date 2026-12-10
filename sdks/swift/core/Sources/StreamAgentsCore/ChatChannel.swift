import Foundation
import StreamCore

/// The messages of a Stream Chat channel as far as they are loaded, and what its live updates
/// carry: a value, so what a channel's answers and events mean is tested without a network.
struct ChannelState: Sendable {
    /// Oldest first, as the channel shows them: a thread's replies are not among them, and a
    /// message marked deleted is, as Stream lists it, for the feed to leave out.
    private(set) var messages: [ChannelMessage] = []
    /// Whether the oldest message loaded is the channel's first.
    private(set) var hasLoadedAllPrevious = false
    /// Each reply's thinking in full, from its live updates. A stored step keeps only its opening.
    private(set) var reasoning = LiveReasoning()
    /// When Stream last changed each message the last watch read, by its id, until an event
    /// replaces it: an event older than that came while the channel was read, and is already in
    /// what was read.
    private var read: [String: Double] = [:]

    /// Takes in the channel's newest messages, `page`, asked for `limit` at a time, as a channel
    /// reads them each time it is watched. What was loaded before them is kept when the page
    /// starts at a message already held, so a socket that opened again misses nothing: from that
    /// message on, the page is what the channel holds now, which leaves out what was deleted for
    /// good meanwhile. A page with no message held, after more than a page came meanwhile, starts
    /// over from it. A page shorter than `limit` is the whole channel.
    mutating func load(latest page: [ChannelMessage], limit: Int) {
        let shown = page.filter { !$0.isThreadReply }
        read = Dictionary(shown.compactMap { message in message.changedAt.map { (message.id, $0) } }) { _, last in last }
        if page.count < limit {
            messages = shown
            hasLoadedAllPrevious = true
        } else if let first = shown.first, let held = messages.firstIndex(where: { $0.id == first.id }) {
            messages = Array(messages[..<held]) + shown
        } else {
            messages = shown
            hasLoadedAllPrevious = false
        }
    }

    /// Takes in the page before `oldest`, asked for `limit` at a time, saying whether it was
    /// taken. A page that no longer comes before the oldest message, as when the channel was read
    /// again meanwhile, is not.
    mutating func load(older page: [ChannelMessage], before oldest: String, limit: Int) -> Bool {
        guard messages.first?.id == oldest else { return false }
        let held = Set(messages.map(\.id))
        messages = page.filter { !$0.isThreadReply && !held.contains($0.id) } + messages
        hasLoadedAllPrevious = page.count < limit
        return true
    }

    /// Starts over, as after the channel was truncated.
    mutating func clear() {
        messages = []
        hasLoadedAllPrevious = false
        read = [:]
    }

    /// Takes in one of the channel's events, saying whether what it shows changed. A new
    /// message joins the end; an update replaces the message, and carries the next window of a
    /// reply's thinking; a message deleted for good goes, and one marked deleted is replaced. A
    /// message older than what the last watch read of it, as an update that came while the
    /// channel was read and is already in what was read, does not replace it. After the first
    /// that does, events replace it in the order they come, which is Stream's, whatever their
    /// timestamps say.
    mutating func apply(_ event: ChatEvent) -> Bool {
        guard let message = event.message else { return false }
        let held = messages.firstIndex { $0.id == message.id }
        switch event.type {
        case "message.new":
            guard !message.isThreadReply else { return false }
            if let held {
                guard !isOlderThanRead(message) else { return false }
                messages[held] = message
            } else {
                messages.append(message)
            }
            return true
        case "message.updated":
            // Every update is read, as the channel's list could fold several into one, and each
            // carries its own window of the reply's thinking.
            let before = reasoning
            reasoning.read(message.custom, of: message.id)
            guard let held, !isOlderThanRead(message) else { return reasoning != before }
            messages[held] = message
            return true
        case "message.deleted":
            guard let held else { return false }
            read[message.id] = nil
            if event.isHardDelete {
                messages.remove(at: held)
            } else {
                messages[held] = message
            }
            return true
        default:
            return false
        }
    }

    /// Whether Stream changed `message` before the last watch read it. One that is not replaces
    /// what was read, so the next event is taken as it comes. One that does not say when is not.
    private mutating func isOlderThanRead(_ message: ChannelMessage) -> Bool {
        guard let since = read[message.id] else { return false }
        if let changed = message.changedAt, changed < since { return true }
        read[message.id] = nil
        return false
    }
}

/// A Stream Chat channel watched over the user's `ChatConnection`: its newest messages, older ones
/// as they are asked for, and every change after.
///
/// One sequential read: what the connection says while the channel waits on Stream queues behind
/// it, so an update that arrives while a query is answered is applied after what the query says.
/// Each time the connection's socket opens again, the channel is watched with it and its newest
/// messages read again. When Stream fails that, the channel waits to ask again without holding up
/// the read: a socket that opens meanwhile is watched at once. The last channel following a
/// channel to go stops watching it (`ChatConnection.leave`).
@MainActor
final class ChatChannel {
    let cid: ChannelID
    private let connection: ChatConnection
    private(set) var state = ChannelState()
    /// Why the channel stopped following Stream, until it is watched again: the connection was
    /// refused for good, or Stream refused to watch the channel.
    private(set) var failure: AgentsError?
    /// Told each time `state` or `failure` changes.
    var changed: () -> Void = {}
    /// The socket the channel is watched over.
    private var watched = ""
    private var subscription: UUID?
    private var pump: Task<Void, Never>?
    /// The waits before asking Stream again to watch the channel, started over once it is.
    private var retries: any RetryStrategy
    /// Waiting to ask again, which a socket that opens meanwhile cuts short.
    private var reminder: Task<Void, Never>?

    /// How many messages a page holds, as Stream Chat's own channel loads them.
    static let pageSize = 25

    init(_ cid: ChannelID, on connection: ChatConnection, retries: any RetryStrategy = DefaultRetryStrategy()) {
        self.cid = cid
        self.connection = connection
        self.retries = retries
    }

    deinit {
        pump?.cancel()
        reminder?.cancel()
        if let subscription {
            Task { @MainActor [connection, cid] in
                connection.unsubscribe(subscription)
                connection.leave(cid)
            }
        }
    }

    /// Watches the channel and reads its newest messages, then follows it. Throws what Stream
    /// refused it with.
    func start() async throws {
        let (subscription, signals) = connection.subscribe()
        self.subscription = subscription
        connection.join(cid)
        do {
            try await watch(try await connection.connected())
        } catch {
            connection.unsubscribe(subscription)
            connection.leave(cid)
            self.subscription = nil
            throw error
        }
        pump = Task { [weak self] in
            for await signal in signals {
                // Weakly, and only while a signal is handled, so a channel nobody holds stops.
                guard let self else { return }
                await self.take(signal)
            }
        }
    }

    /// Loads the page of messages before the oldest one loaded.
    func loadOlderMessages() async throws {
        guard !state.hasLoadedAllPrevious, let oldest = state.messages.first?.id else { return }
        let page = try await connection.query(
            cid,
            [
                "state": true, "watch": false, "presence": false,
                "messages": ["limit": .number(Double(Self.pageSize)), "id_lt": .string(oldest)],
            ])
        if state.load(older: page, before: oldest, limit: Self.pageSize) {
            changed()
        }
    }

    /// Takes in what the connection says: an event is applied, and the channel is watched again
    /// over a socket that opened since, or the same one after the channel was truncated.
    private func take(_ signal: ChatConnection.Signal) async {
        switch signal {
        case .connected(let id):
            guard id != watched else { return }
            await rewatch(id)
        case .event(let event):
            guard event.cid == cid.rawValue else { return }
            if event.type == "channel.truncated" {
                state.clear()
                changed()
                // Not watched as it is now until it is read again, over the socket open now: one
                // truncated again while it waits to be read is read then too.
                watched = ""
                await rewatch(connection.connectionID ?? "")
            } else if state.apply(event) {
                changed()
            }
        case .failed(let failure):
            self.failure = failure
            changed()
        }
    }

    /// Watches the channel with the socket `id` and reads its newest messages, as `watch`, unless
    /// the socket is gone. Failed, it is asked again after a wait, which the connection ends by
    /// saying the socket is open (`ChatConnection.remind`); refused for good, it says why.
    private func rewatch(_ id: String) async {
        reminder?.cancel()
        reminder = nil
        guard connection.connectionID == id else { return }
        do {
            try await watch(id)
            retries.resetConsecutiveFailures()
        } catch AgentsError.http(let refusal) where refusal.isRefusal {
            failure = .http(refusal)
            changed()
        } catch {
            guard connection.connectionID == id, let subscription else { return }
            let wait = retries.getDelayAfterTheFailure()
            reminder = Task { [connection] in
                try? await Task.sleep(nanoseconds: UInt64(wait * 1_000_000_000))
                guard !Task.isCancelled else { return }
                connection.remind(subscription, of: id)
            }
        }
    }

    /// Watches the channel with the socket `id`, reading its newest messages.
    private func watch(_ id: String) async throws {
        let page = try await connection.query(
            cid,
            ["watch": true, "state": true, "presence": false, "messages": ["limit": .number(Double(Self.pageSize))]],
            connectionID: id)
        watched = id
        failure = nil
        state.load(latest: page, limit: Self.pageSize)
        changed()
    }
}
