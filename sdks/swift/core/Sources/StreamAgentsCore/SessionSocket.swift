import Foundation
import StreamCore

/// The socket carrying one conversation.
///
/// This is hand-written because OpenAPI stops at the upgrade. It is an actor so that the read
/// loop and the sends cannot race over the task, and so that closing twice is harmless.
///
/// `URLSessionWebSocketTask` answers the router's pings itself, but never says when one came, and
/// a connection whose far end went away without a close (out of a network's range, a node lost)
/// is never read as gone: `receive()` waits on. So a socket that asks for the router's
/// healthchecks (`healthcheck=true`) takes three of them going by with nothing read as the
/// connection lost.
/// How big one frame may be. A transcript event carries a sentence, and a tool call carries the
/// arguments a model wrote, so a megabyte is generous.
private let maximumFrameSize = 1 << 20

/// How many of the router's healthchecks may go by with nothing read before the socket is taken
/// for gone: one late healthcheck, or a frame slow to arrive, is not a dead connection.
private let healthchecksMissed = 3.0

actor SessionSocket {
    private let url: URL
    private let headers: [String: String]
    private let urlSession: URLSession
    private var task: URLSessionWebSocketTask?
    private var reader: Task<Void, Never>?
    /// Whether the router took the last `open`'s upgrade, so the conversation's frames reach it.
    private(set) var isOpen = false
    /// How many times this socket was opened, which names the opening a drop is meant for.
    private(set) var openings = 0
    /// The stream the last `open` handed out, which a drop ends.
    private var events: AsyncThrowingStream<AgentEvent, any Error>.Continuation?
    /// When the last frame was read, as `uptime`, and how often the router last said it sends a
    /// healthcheck. Nothing is timed until a socket's first healthcheck: a router from before
    /// healthchecks sends none, and its quiet socket is not a dead one.
    private var heard: TimeInterval = 0
    private var interval: TimeInterval?
    /// Waits for the next healthcheck, and drops the socket when it is too late.
    private var watchdog: Task<Void, Never>?

    init(url: URL, headers: [String: String], urlSession: URLSession = .shared) {
        self.url = url
        self.headers = headers
        self.urlSession = urlSession
    }

    /// Opens the socket and starts reading, returning once the upgrade is answered, either way.
    ///
    /// The stream is returned rather than exposed as a property so that it cannot be attached
    /// to twice, and so there is no window between opening and attaching in which an event
    /// could be dropped: reading does not begin until the stream exists. `headers` are added
    /// to the ones this socket was made with, for credentials only known once it opens, and
    /// `query` to its URL, for what only this opening asks, such as where to resume from. A
    /// refused upgrade ends the stream with what the router answered. Opening it again, such as
    /// after a refused upgrade, closes what the last `open` opened first.
    func open(
        headers extra: [String: String] = [:], query: [URLQueryItem] = []
    ) async -> AsyncThrowingStream<AgentEvent, any Error> {
        // Otherwise it runs on, replaced as `task`, with nothing left to close it.
        close()
        var url = url
        if !query.isEmpty {
            var components = URLComponents(url: url, resolvingAgainstBaseURL: false)!
            components.queryItems = (components.queryItems ?? []) + query
            url = components.url!
        }
        var request = URLRequest(url: url)
        let merged = headers.merging(extra, uniquingKeysWith: { _, new in new })
        for (name, value) in merged {
            request.setValue(value, forHTTPHeaderField: name)
        }
        if let auth = merged["Authorization"], auth.hasPrefix("Bearer ") {
            let token = String(auth.dropFirst("Bearer ".count))
            if !token.isEmpty {
                request.setValue(
                    "\(Backend.wsProtocol), \(Backend.wsAuthProtocolPrefix)\(token)",
                    forHTTPHeaderField: "Sec-WebSocket-Protocol")
            }
        }

        openings += 1
        heard = Self.uptime
        let task = urlSession.webSocketTask(with: request)
        // A conversation's frames are a few kilobytes at most. Without a ceiling, a socket
        // that has gone wrong at the other end can make this process buffer without bound.
        task.maximumMessageSize = maximumFrameSize
        let upgrade = Upgrade()
        task.delegate = upgrade
        self.task = task
        isOpen = false
        task.resume()

        // Unbounded because dropping an event would lose a tool call or the end of a reply.
        // The producer is a network socket, so the queue is bounded in practice by what the
        // router sends.
        let (stream, continuation) = AsyncThrowingStream.makeStream(
            of: AgentEvent.self, bufferingPolicy: .unbounded)
        events = continuation

        reader = Task { [weak self] in
            await self?.read(task: task, into: continuation)
        }

        let opened = await upgrade.answered()
        if self.task === task {
            isOpen = opened
        }
        return stream
    }

    /// Sends one command. Fails if the socket is not open.
    func send(_ command: Command) async throws {
        guard let task else {
            throw AgentsError.socketClosed(code: 0, reason: "the socket is not open")
        }
        let encoded = try JSONEncoder().encode(command)
        do {
            try await task.send(.data(encoded))
        } catch {
            throw AgentsError.transport(error)
        }
    }

    /// Closes the socket. Safe to call more than once.
    func close() {
        reader?.cancel()
        reader = nil
        watchdog?.cancel()
        watchdog = nil
        events = nil
        task?.cancel(with: .normalClosure, reason: nil)
        task = nil
        isOpen = false
    }

    /// Lets the socket of `opening` go as a connection that was lost: its stream ends with
    /// `socketClosed`, which a text session opens it again after, and the router is told it is
    /// going. For a socket that looks open but will carry nothing more: the router's healthchecks
    /// stopped, the network went, or the app's time in the background ran out. An opening since
    /// replaced or closed is left alone.
    func drop(_ opening: Int, because reason: String) {
        guard opening == openings, let task else { return }
        events?.finish(throwing: AgentsError.socketClosed(code: 0, reason: reason))
        events = nil
        reader?.cancel()
        reader = nil
        watchdog?.cancel()
        watchdog = nil
        task.cancel(with: .goingAway, reason: nil)
        self.task = nil
        isOpen = false
    }

    /// Times the socket by the router's healthchecks once one says how often they come. A frame
    /// that does not say is not one to time anything by.
    private func healthcheck(_ event: AgentEvent) {
        guard let every = event["interval_ms"].numberValue, every > 0 else { return }
        interval = every / 1000
        guard watchdog == nil else { return }
        let opening = openings
        watchdog = Task { [weak self] in await self?.watch(opening) }
    }

    /// Drops the socket of `opening` once `healthchecksMissed` healthchecks went by with nothing read.
    private func watch(_ opening: Int) async {
        while !Task.isCancelled, opening == openings, let interval {
            let left = heard + interval * healthchecksMissed - Self.uptime
            guard left > 0 else {
                let silence = String(format: "%g", interval * healthchecksMissed)
                return drop(opening, because: "nothing came from the router for \(silence) seconds")
            }
            try? await Task.sleep(nanoseconds: UInt64(left * 1_000_000_000))
        }
    }

    /// Seconds since the device started, which a change of the clock does not move.
    private static var uptime: TimeInterval { ProcessInfo.processInfo.systemUptime }

    private func read(
        task: URLSessionWebSocketTask,
        into continuation: AsyncThrowingStream<AgentEvent, any Error>.Continuation
    ) async {
        let decoder = JSONDecoder()
        while !Task.isCancelled {
            let message: URLSessionWebSocketTask.Message
            do {
                message = try await task.receive()
            } catch {
                // A cancelled read is a close we asked for, not a failure to report.
                if Task.isCancelled {
                    continuation.finish()
                } else if let refused = task.response as? HTTPURLResponse, refused.statusCode != 101 {
                    // URLSession hands over a refused upgrade's status and headers, never its
                    // body, so the router's envelope cannot be read here.
                    continuation.finish(throwing: AgentsError.http(HTTPFailure(refused, body: Data())))
                } else if case let closed = Self.closing(task), closed.code != 1000, closed.code != 1005 {
                    // What the router said, where it said anything, rather than what URLSession
                    // made of the connection going.
                    continuation.finish(
                        throwing: AgentsError.socketClosed(
                            code: closed.code,
                            reason: closed.reason.isEmpty ? (error as NSError).localizedDescription : closed.reason))
                } else {
                    // How the router closes a socket once its session ended: the conversation
                    // is over, and nothing went wrong. A close that names no code is read the
                    // same way, as the JavaScript SDK reads it.
                    continuation.finish()
                }
                return
            }

            // A reader whose socket was replaced while it waited hands on nothing more.
            guard self.task === task else { break }
            heard = Self.uptime
            let payload: Data
            switch message {
            case .data(let data):
                payload = data
            case .string(let text):
                payload = Data(text.utf8)
            @unknown default:
                continue
            }

            // A frame this SDK cannot read is skipped rather than ending the conversation,
            // which is what the router does with a command it cannot read.
            // A healthcheck is the socket's, not the conversation's: it only says the socket is alive.
            if let event = try? decoder.decode(AgentEvent.self, from: payload) {
                if event.kind == .healthcheck {
                    healthcheck(event)
                } else {
                    continuation.yield(event)
                }
            }
        }
        continuation.finish()
    }
}

extension SessionSocket {
    /// The code and reason the far end closed `task` with: 0 when no close frame came, as when
    /// the connection was lost. URLSession names only the codes it knows: one it does not, such
    /// as the 1012 the router closes with on its way down, it reports as 1005, no code, with the
    /// whole close payload as the reason, and a payload starts with its code.
    static func closing(_ task: URLSessionWebSocketTask) -> (code: Int, reason: String) {
        let payload = [UInt8](task.closeReason ?? Data())
        if task.closeCode == .noStatusReceived, payload.count >= 2 {
            return (Int(payload[0]) << 8 | Int(payload[1]), String(decoding: payload.dropFirst(2), as: UTF8.self))
        }
        return (task.closeCode.rawValue, String(decoding: payload, as: UTF8.self))
    }
}

/// Tells whoever opened a socket when its upgrade was answered: taken, or the task ended first.
/// The task's own delegate, so it works whatever session the app hands over. The router's socket
/// and Stream Chat's both wait on it.
final class Upgrade: NSObject, URLSessionWebSocketDelegate, Sendable {
    private struct State {
        var opened: Bool?
        var waiting: CheckedContinuation<Bool, Never>?
    }

    private let state = AllocatedUnfairLock(State())

    /// Whether the upgrade was taken, once it was answered.
    func answered() async -> Bool {
        await withCheckedContinuation { continuation in
            let opened = state.withLock { state -> Bool? in
                if state.opened == nil { state.waiting = continuation }
                return state.opened
            }
            if let opened { continuation.resume(returning: opened) }
        }
    }

    func urlSession(
        _ session: URLSession, webSocketTask: URLSessionWebSocketTask, didOpenWithProtocol protocol: String?
    ) {
        answer(true)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
        answer(false)
    }

    private func answer(_ opened: Bool) {
        let waiting = state.withLock { state -> CheckedContinuation<Bool, Never>? in
            guard state.opened == nil else { return nil }
            state.opened = opened
            defer { state.waiting = nil }
            return state.waiting
        }
        waiting?.resume(returning: opened)
    }
}
