import Foundation
import StreamCore

/// How big one frame from Stream Chat may be. A message with its steps is a few kilobytes, so a
/// megabyte is generous; without a ceiling, a socket gone wrong at the far end buffers without
/// bound.
private let maximumChatFrameSize = 1 << 20

/// The socket to Stream Chat that every channel the user follows is watched over
/// (`ChatConnection`).
///
/// This is Stream Chat's v2 connect: the upgrade carries the app's key and no token, and the
/// first frame sent is the token and who the user is, so the token never goes in a URL. Stream
/// answers it with `connection.ok`, naming the connection a channel is watched with, or with
/// `connection.error` and a close.
///
/// Stream closes a socket it heard nothing from for 35 seconds, and answers every frame it hears
/// with a `health.check`. It answers a WebSocket ping with one too but never with a pong, so this
/// sends a health check frame of its own every `Health.every`, and takes no answer within
/// `Health.answerWithin` as the connection lost: `receive()` never notices a connection that went
/// away without a close. An actor, so the read loop and the sends cannot race over the task.
actor ChatSocket {
    /// How often a health check is sent, and how soon Stream must answer it.
    struct Health: Sendable {
        var every: TimeInterval = 25
        var answerWithin: TimeInterval = 10
    }

    private let url: URL
    private let headers: [String: String]
    private let urlSession: URLSession
    private let health: Health
    private var task: URLSessionWebSocketTask?
    private var reader: Task<Void, Never>?
    private var watchdog: Task<Void, Never>?
    /// How many times this socket was opened, which names the opening a drop is meant for.
    private(set) var openings = 0
    /// The stream the last `open` hands out, which a drop or a close ends.
    private var events: AsyncThrowingStream<ChatEvent, any Error>.Continuation?
    /// The last `open`, waiting for Stream to say whether it is connected.
    private var handshake: CheckedContinuation<String, any Error>?
    /// The connection Stream named, which a health check names back.
    private var connectionID = ""
    /// When the last frame was read, as uptime.
    private var heard: TimeInterval = 0

    init(url: URL, headers: [String: String], urlSession: URLSession, health: Health = Health()) {
        self.url = url
        self.headers = headers
        self.urlSession = urlSession
        self.health = health
    }

    /// Opens the socket and sends `auth` as its first frame, returning once Stream says it is
    /// connected: the connection's id, the opening a drop names, and every event after it.
    ///
    /// Throws what Stream refused the connection with, an `http` failure carrying Stream's code,
    /// or `socketClosed` when the socket ended first. Opening it again closes what the last
    /// `open` opened.
    func open(auth: Data) async throws -> (connectionID: String, opening: Int, events: AsyncThrowingStream<ChatEvent, any Error>) {
        close()
        openings += 1
        let opening = openings
        var request = URLRequest(url: url)
        for (name, value) in headers {
            request.setValue(value, forHTTPHeaderField: name)
        }
        let task = urlSession.webSocketTask(with: request)
        task.maximumMessageSize = maximumChatFrameSize
        let upgrade = Upgrade()
        task.delegate = upgrade
        self.task = task
        heard = Self.uptime
        connectionID = ""
        // Unbounded: dropping one would leave a message as it was. The producer is a network
        // socket, so the queue is bounded in practice by what Stream sends.
        let (stream, continuation) = AsyncThrowingStream.makeStream(of: ChatEvent.self, bufferingPolicy: .unbounded)
        events = continuation
        task.resume()

        let opened = await upgrade.answered()
        guard opening == openings else { throw Self.closedMeanwhile }
        guard opened else {
            let failure: AgentsError =
                if let refused = task.response as? HTTPURLResponse, refused.statusCode != 101 {
                    // URLSession hands over a refused upgrade's status and headers, never its body.
                    .http(HTTPFailure(refused, body: Data()))
                } else {
                    .transport(task.error ?? URLError(.cannotConnectToHost))
                }
            close()
            throw failure
        }
        do {
            try await task.send(.string(String(decoding: auth, as: UTF8.self)))
        } catch {
            if opening == openings { close() }
            throw AgentsError.transport(error)
        }
        guard opening == openings else { throw Self.closedMeanwhile }
        let id = try await withCheckedThrowingContinuation { continuation in
            handshake = continuation
            reader = Task { [weak self] in await self?.read(task, opening) }
            watchdog = Task { [weak self] in await self?.watch(opening) }
        }
        return (id, opening, stream)
    }

    /// Closes the socket, ending its stream as a close asked for rather than a failure. Safe to
    /// call more than once. An `open` still waiting on Stream throws, rather than going on with
    /// a socket closed under it.
    func close() {
        openings += 1
        end(nil)
        task?.cancel(with: .normalClosure, reason: nil)
        task = nil
    }

    /// Closes the socket if it is still the one `opening` opened, for an opening nobody wants any
    /// more. One since replaced or closed is left alone.
    func close(_ opening: Int) {
        guard opening == openings else { return }
        close()
    }

    /// Lets the socket of `opening` go as a connection that was lost: its stream ends with
    /// `socketClosed`, which `ChatConnection` opens it again after, and Stream is told it is
    /// going. For a socket that looks open but will carry nothing more: Stream stopped answering
    /// health checks, the network went, or the app's time in the background ran out. An opening
    /// since replaced or closed is left alone.
    func drop(_ opening: Int, because reason: String) {
        guard opening == openings, let task else { return }
        end(AgentsError.socketClosed(code: 0, reason: reason))
        task.cancel(with: .goingAway, reason: nil)
        self.task = nil
    }

    /// Ends the opening's stream, and its handshake if it is still waiting, with `failure`, or as a
    /// close asked for when there is none.
    private func end(_ failure: AgentsError?) {
        reader?.cancel()
        reader = nil
        watchdog?.cancel()
        watchdog = nil
        handshake?.resume(throwing: failure ?? Self.closedMeanwhile)
        handshake = nil
        if let failure {
            events?.finish(throwing: failure)
        } else {
            events?.finish()
        }
        events = nil
    }

    private static let closedMeanwhile = AgentsError.socketClosed(code: 1000, reason: "the Stream Chat socket was closed")

    /// Reads `opening`'s frames until it ends. The first that says whether the connection was
    /// taken settles the handshake; a health check only says the socket is alive; every other
    /// event is handed on, and one that cannot be read is skipped.
    private func read(_ task: URLSessionWebSocketTask, _ opening: Int) async {
        while !Task.isCancelled {
            let message: URLSessionWebSocketTask.Message
            do {
                message = try await task.receive()
            } catch {
                // A cancelled read is a close asked for, which `close` or `drop` already ended.
                guard !Task.isCancelled, opening == openings else { return }
                // Stream closing the socket, with any code, is the connection going: it is opened
                // again, as Stream Chat's own client opens it.
                let closed = SessionSocket.closing(task)
                end(
                    AgentsError.socketClosed(
                        code: closed.code,
                        reason: closed.reason.isEmpty ? (error as NSError).localizedDescription : closed.reason))
                return
            }
            guard opening == openings else { return }
            heard = Self.uptime
            let payload: Data
            switch message {
            case .data(let data): payload = data
            case .string(let text): payload = Data(text.utf8)
            @unknown default: continue
            }
            guard let event = ChatEvent(payload) else { continue }
            switch event.type {
            case "health.check":
                continue
            case "connection.ok":
                connectionID = event.connectionID
                handshake?.resume(returning: event.connectionID)
                handshake = nil
            case "connection.error":
                end(.http(event.failure))
                task.cancel(with: .normalClosure, reason: nil)
                self.task = nil
                return
            default:
                events?.yield(event)
            }
        }
    }

    /// Sends `opening` a health check every `Health.every`, and drops it when nothing came back
    /// within `Health.answerWithin`. Before Stream said it is connected too, so a handshake it
    /// never answers ends.
    private func watch(_ opening: Int) async {
        let quiet = max(0, health.every - health.answerWithin)
        while !Task.isCancelled, opening == openings {
            try? await Task.sleep(nanoseconds: UInt64(quiet * 1_000_000_000))
            guard !Task.isCancelled, opening == openings, let task else { return }
            let sent = Self.uptime
            let check = #"[{"type":"health.check","client_id":"\#(connectionID)"}]"#
            try? await task.send(.string(check))
            try? await Task.sleep(nanoseconds: UInt64(health.answerWithin * 1_000_000_000))
            guard !Task.isCancelled, opening == openings else { return }
            if heard < sent {
                let silence = String(format: "%g", health.answerWithin)
                return drop(opening, because: "Stream Chat did not answer a health check within \(silence) seconds")
            }
        }
    }

    /// Seconds since the device started, which a change of the clock does not move.
    private static var uptime: TimeInterval { ProcessInfo.processInfo.systemUptime }
}
