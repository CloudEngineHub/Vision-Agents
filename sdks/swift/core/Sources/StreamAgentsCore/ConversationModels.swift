import Foundation
import StreamCore

/// What the agent is doing about the latest question, for an indicator: `AgentSessionState.status`.
public enum ThinkingStatus: Sendable {
    /// Nothing is being answered.
    case idle
    /// The agent works on the answer before any of it shows. `label` says on what, such as
    /// "Working on web search", or is nil.
    case thinking(label: String? = nil)
    /// The reply is being written.
    case streaming
    /// The question did not get through, or the agent could not answer it. `canRetry` says
    /// whether asking again can help: a question that failed to send can be sent again, while a
    /// model that failed is only dismissed.
    case error(message: String, cause: AgentsError? = nil, canRetry: Bool = true)

    /// Whether the agent is thinking or writing.
    public var isBusy: Bool {
        switch self {
        case .thinking, .streaming: true
        case .idle, .error: false
        }
    }
}

extension ThinkingStatus: Equatable {
    /// Two errors are the same when they say the same and offer the same; their causes are not
    /// compared, since an error has no equality.
    public static func == (lhs: ThinkingStatus, rhs: ThinkingStatus) -> Bool {
        switch (lhs, rhs) {
        case (.idle, .idle), (.streaming, .streaming): true
        case let (.thinking(lhs), .thinking(rhs)): lhs == rhs
        case let (.error(lhs, _, lhsRetry), .error(rhs, _, rhsRetry)): lhs == rhs && lhsRetry == rhsRetry
        default: false
        }
    }
}

/// Where an `AgentSessionState` is with its session.
public enum SessionConnectionState: Sendable {
    /// Connection error details surfaced when opening a session fails, for ``SessionErrorState``.
    public struct Failed: Sendable {
        public var message: String
        public var cause: AgentsError?
        public var isOffline: Bool

        public init(message: String, cause: AgentsError? = nil, isOffline: Bool = false) {
            self.message = message
            self.cause = cause
            self.isOffline = isOffline
        }
    }

    /// Nothing is open yet: the first question, `open()` or the call opens the session.
    case idle
    /// The session is being opened.
    case connecting
    /// The session is open and its conversation shows.
    case ready
    /// The session could not be opened, or its conversation's channel stopped following it, as
    /// when Stream refused the user's token for good. `message` is for a person, `isOffline`
    /// says the device could not reach the network, and `retry()` tries again.
    case failed(message: String, cause: AgentsError? = nil, isOffline: Bool = false)

    /// Connection error details when the state is `.failed`, or nil otherwise.
    public var failedDetails: Failed? {
        guard case .failed(let message, let cause, let isOffline) = self else { return nil }
        return Failed(message: message, cause: cause, isOffline: isOffline)
    }
}

extension SessionConnectionState.Failed: Equatable {
    public static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.message == rhs.message && lhs.isOffline == rhs.isOffline
    }
}

extension SessionConnectionState: Equatable {
    /// Two failures are the same when they say the same; their causes are not compared.
    public static func == (lhs: SessionConnectionState, rhs: SessionConnectionState) -> Bool {
        switch (lhs, rhs) {
        case (.idle, .idle), (.connecting, .connecting), (.ready, .ready): true
        case let (.failed(lhs, _, lhsOffline), .failed(rhs, _, rhsOffline)): lhs == rhs && lhsOffline == rhsOffline
        default: false
        }
    }
}

/// Who wrote an `AIMessage`.
public enum MessageRole: String, Sendable, Hashable {
    case user
    case assistant
}

/// What a message carries besides its text: a photo, an audio note, a video or a file.
public struct MessageAttachment: Sendable, Hashable {
    public enum Kind: Sendable, Hashable {
        case image, audio, video, file
    }

    public var kind: Kind
    public var url: URL?
    public var name: String?
    public var size: Int64?
    public var mimeType: String?
    /// What else Stream Chat keeps for it.
    public var extraData: [String: RawJSON]

    public init(
        kind: Kind, url: URL? = nil, name: String? = nil, size: Int64? = nil, mimeType: String? = nil,
        extraData: [String: RawJSON] = [:]
    ) {
        self.kind = kind
        self.url = url
        self.name = name
        self.size = size
        self.mimeType = mimeType
        self.extraData = extraData
    }

    public static func image(_ url: URL, name: String? = nil) -> MessageAttachment {
        MessageAttachment(kind: .image, url: url, name: name, mimeType: "image/*")
    }

    /// A file, an image, audio or video one as such by its MIME type.
    public static func file(_ url: URL, name: String? = nil, size: Int64? = nil, mimeType: String? = nil) -> MessageAttachment {
        let type = mimeType ?? ""
        let kind: Kind =
            if type.hasPrefix("image/") {
                .image
            } else if type.hasPrefix("audio/") {
                .audio
            } else if type.hasPrefix("video/") {
                .video
            } else {
                .file
            }
        return MessageAttachment(kind: kind, url: url, name: name, size: size, mimeType: mimeType)
    }
}

/// Where a tool call is, as a reply shows it. A status the router added after this SDK shipped
/// keeps its `rawValue`, equals none of these, and counts as still running.
public struct ToolCallStatus: RawRepresentable, Sendable, Hashable {
    public let rawValue: String
    public init(rawValue: String) { self.rawValue = rawValue }

    public static let running = ToolCallStatus(rawValue: "running")
    /// Waiting for the person to allow or decline it: its `approval` says what to ask.
    public static let awaitingApproval = ToolCallStatus(rawValue: "awaiting_approval")
    /// Waiting for the person to sign in at a provider: its `authorization` says where.
    public static let awaitingAuthorization = ToolCallStatus(rawValue: "awaiting_authorization")
    public static let completed = ToolCallStatus(rawValue: "completed")
    public static let failed = ToolCallStatus(rawValue: "failed")
    public static let cancelled = ToolCallStatus(rawValue: "cancelled")

    /// Whether the call is still under way, so its timer goes on: running, waiting for the
    /// person, or in a status this SDK does not know.
    public var isRunning: Bool { !isFinished }

    /// Whether the call is over, one way or another.
    public var isFinished: Bool { self == .completed || self == .failed || self == .cancelled }

    /// Whether the call waits for the person to allow it or to sign in.
    public var requiresUserAction: Bool { self == .awaitingApproval || self == .awaitingAuthorization }
}

/// A tool's question to the person before its call runs, for an approval card. `isSending` is
/// true while their answer is on its way, and `failed` once it could not be sent, so they can
/// answer again.
public struct ToolApproval: Sendable, Hashable, Identifiable {
    /// The call's id, which `decideTool` answers.
    public var id: String
    public var title: String
    public var message: String
    /// The model's own words for why it wants the call, or nil.
    public var reason: String?
    public var allowTitle: String
    public var declineTitle: String
    public var isSending: Bool
    public var failed: Bool

    public init(
        id: String = "", title: String, message: String = "", reason: String? = nil, allowTitle: String = "Allow",
        declineTitle: String = "Decline", isSending: Bool = false, failed: Bool = false
    ) {
        self.id = id
        self.title = title
        self.message = message
        self.reason = reason
        self.allowTitle = allowTitle
        self.declineTitle = declineTitle
        self.isSending = isSending
        self.failed = failed
    }
}

/// A sign-in a connector's call waits for, for a card that offers it. `isSending` is true while
/// the sign-in or the decline is under way, `failed` once it could not go through, and `canRetry`
/// when an expired or failed sign-in can be retried via `retryToolAuthorization(_:)`.
public struct ToolAuthorization: Sendable, Hashable, Identifiable {
    /// The call's id, which `connectTool` and `declineToolAuthorization` answer.
    public var id: String
    public var title: String
    /// The connector's display name (such as `"GitHub"`), when supplied by the router.
    public var providerName: String?
    public var message: String
    /// The page to sign in at, with the handoff token in its fragment, or nil when the reply
    /// shows none yet.
    public var url: URL?
    /// Custom connect button label supplied by the router, or nil to use the localized default.
    public var connectTitle: String?
    /// Custom decline button label supplied by the router, or nil to use the localized default.
    public var declineTitle: String?
    public var isSending: Bool
    public var failed: Bool
    /// Whether the sign-in expired or failed and can be retried by starting a fresh sign-in flow.
    public var canRetry: Bool

    public init(
        id: String = "", title: String, providerName: String? = nil, message: String = "", url: URL? = nil,
        connectTitle: String? = nil, declineTitle: String? = nil, isSending: Bool = false, failed: Bool = false,
        canRetry: Bool = false
    ) {
        self.id = id
        self.title = title
        self.providerName = providerName
        self.message = message
        self.url = url
        self.connectTitle = connectTitle
        self.declineTitle = declineTitle
        self.isSending = isSending
        self.failed = failed
        self.canRetry = canRetry
    }
}

/// A tool call, as a reply's part (`MessagePart.tool`) or while the agent works on an answer
/// (`AgentSessionState.activeToolCalls`).
public struct ToolCall: Sendable, Hashable, Identifiable {
    public var id: String
    /// The tool's name.
    public var name: String
    /// What to call it for a person: the title its tool was declared with, or its name in words.
    public var title: String
    public var status: ToolCallStatus
    /// More about it, such as how it is going, or nil.
    public var detail: String?
    /// When it began, as this device saw it, or nil.
    public var startedAt: Date?
    /// How long it took, once it ended, or how long it had run when last reported.
    public var duration: TimeInterval?
    public var approval: ToolApproval?
    public var authorization: ToolAuthorization?
    /// How long the router waits for the call, from when it began, before it fails it, when the
    /// app set it: the tool's `AgentTool.timeout` or the session's `SessionOptions.toolTimeout`.
    /// Nil when this device does not know it.
    public var timeout: TimeInterval?
    /// Whether the person answers the call's question out loud: on a call the router says the
    /// question of a tool declared with an `approval` and runs the call only once they say yes,
    /// so no card or button answers it. `VoiceState` sets it.
    public var isAskedAloud = false

    public init(
        id: String, name: String, title: String? = nil, status: ToolCallStatus = .running, detail: String? = nil,
        startedAt: Date? = nil, duration: TimeInterval? = nil, approval: ToolApproval? = nil,
        authorization: ToolAuthorization? = nil, timeout: TimeInterval? = nil
    ) {
        self.id = id
        self.name = name
        self.title = title ?? Self.humanized(name)
        self.status = status
        self.detail = detail
        self.startedAt = startedAt
        self.duration = duration
        self.approval = approval
        self.authorization = authorization
        self.timeout = timeout
    }

    /// Whether the call is still under way, so its timer goes on.
    public var isRunning: Bool { status.isRunning }

    /// How long the call has run at `now`: how long it took once it ended, and otherwise the
    /// time since it began.
    public func elapsed(at now: Date = Date()) -> TimeInterval {
        if !isRunning, let duration { return max(0, duration) }
        if let startedAt { return max(now.timeIntervalSince(startedAt), duration ?? 0) }
        return max(0, duration ?? 0)
    }

    /// When the router stops waiting for the person, for a call that waits for them and whose
    /// `timeout` and start this device knows, or nil.
    public var deadline: ToolCallDeadline? {
        guard status.requiresUserAction, let startedAt, let timeout, timeout > 0 else { return nil }
        return ToolCallDeadline(startedAt: startedAt, timeout: timeout)
    }

    /// A tool's name in words: `get_live_weather` is "Get live weather", `searchDocs` "Search docs".
    static func humanized(_ name: String) -> String {
        var spaced = ""
        var previous: Character?
        for character in name {
            if let previous, previous.isLowercase || previous.isNumber, character.isUppercase {
                spaced.append(" ")
            }
            spaced.append(character == "_" || character == "-" ? " " : character)
            previous = character
        }
        let words = spaced.split(whereSeparator: \.isWhitespace).joined(separator: " ").lowercased()
        guard let first = words.first else { return "Running tool" }
        return first.uppercased() + words.dropFirst()
    }
}

/// When the router stops waiting for a tool call, for a countdown such as "25s left".
public struct ToolCallDeadline: Sendable, Hashable {
    /// When the router fails the call unless it was answered.
    public var date: Date

    /// The deadline of a call that began at `startedAt` and may take `timeout` seconds.
    public init(startedAt: Date, timeout: TimeInterval) {
        date = startedAt.addingTimeInterval(timeout)
    }

    /// The whole seconds left at `now`, rounded up so the last second shows as 1, or nil once
    /// none are left. Also nil while more is left than the longest timeout the router can be
    /// sent, such as with an infinite one: there is no countdown to show.
    public func secondsLeft(at now: Date = Date()) -> Int? {
        let left = date.timeIntervalSince(now)
        return left > 0 && left <= Self.longest ? Int(left.rounded(.up)) : nil
    }

    // The longest timeout the router can be sent, in whole milliseconds as an Int32.
    private static let longest = TimeInterval(Int32.max) / 1000
}

/// One part of an `AIMessage`, in the order the reply has them: its rounds of thinking and tool
/// calls, then its text, its interactive UI, and the sources it cites.
public enum MessagePart: Sendable, Hashable {
    /// The reply's text, in Markdown.
    case text(String)
    case reasoning(Reasoning)
    case tool(ToolCall)
    case ui(UI)
    case source(Source)

    /// A round of the model's thinking.
    public struct Reasoning: Sendable, Hashable, Identifiable {
        /// `r1`, `r2` and on, numbered across the reply.
        public var id: String
        /// The thinking, whole once the live updates brought it.
        public var text: String
        public var isStreaming: Bool
        /// How long the model thought, once it is done.
        public var duration: TimeInterval?

        public init(id: String, text: String = "", isStreaming: Bool = false, duration: TimeInterval? = nil) {
            self.id = id
            self.text = text
            self.isStreaming = isStreaming
            self.duration = duration
        }
    }

    /// The interactive UI the agent wrote for the reply.
    public struct UI: Sendable, Hashable {
        /// `openui` or `a2ui`.
        public var format: String
        public var content: String
        /// Whether the agent is still writing it.
        public var isStreaming: Bool
        public var version: String?

        public init(format: String, content: String, isStreaming: Bool = false, version: String? = nil) {
            self.format = format
            self.content = content
            self.isStreaming = isStreaming
            self.version = version
        }
    }

    /// A page the reply cites, such as a search result.
    public struct Source: Sendable, Hashable, Identifiable {
        public var id: String
        public var title: String
        /// An `http` or `https` page.
        public var url: URL
        /// What the reply took from it, or nil.
        public var citation: String?

        public init(id: String, title: String, url: URL, citation: String? = nil) {
            self.id = id
            self.title = title
            self.url = url
            self.citation = citation
        }
    }
}

/// One message of an `AgentSessionState`'s conversation.
public struct AIMessage: Sendable, Hashable, Identifiable {
    /// What a list keys the message by.
    public var id: String
    public var role: MessageRole
    public var text: String
    /// Whether the agent is still writing it.
    public var isGenerating: Bool
    public var parts: [MessagePart]
    public var attachments: [MessageAttachment]

    public init(
        id: String, role: MessageRole, text: String = "", isGenerating: Bool = false, parts: [MessagePart] = [],
        attachments: [MessageAttachment] = []
    ) {
        self.id = id
        self.role = role
        self.text = text
        self.isGenerating = isGenerating
        self.parts = parts
        self.attachments = attachments
    }

    /// Whether it is the person's question on its way, which the conversation shows until its
    /// channel has it. Every question shows under the same id while it is on its way.
    public var isPending: Bool { id == SessionChat.pendingID }
}

/// Where a voice call is, for an indicator: `VoiceState.phase`.
public enum CallConnectionState: Sendable, Hashable {
    case idle
    case connecting
    /// On the call, with nobody talking.
    case ready
    case listening
    case thinking
    /// Skills are working on the answer, named here.
    case working([String])
    case speaking
    case failed

    /// Whether a call is being joined or is on.
    public var isActive: Bool { self != .idle && self != .failed }

    /// The phase in words, such as "Working on web search", or empty while there is no call.
    public var statusLabel: String {
        switch self {
        case .idle, .failed: ""
        case .connecting: "Connecting"
        case .ready: "Ready"
        case .listening: "Listening"
        case .thinking: "Thinking"
        case .working(let skills): skills.isEmpty ? "Working" : workingLabel(skills)
        case .speaking: "Speaking"
        }
    }
}

/// A line of what is being said on a call, revealed at the pace of the agent's voice.
public struct VoiceCaption: Sendable, Hashable {
    public var text: String
    /// Whether the person said it, rather than the agent.
    public var isUser: Bool
    /// Whether it still shows: it fades a moment after the talking stops.
    public var isVisible: Bool

    public init(text: String, isUser: Bool, isVisible: Bool = true) {
        self.text = text
        self.isUser = isUser
        self.isVisible = isVisible
    }
}

/// What skills are working on, in words: "Working on web search and calendar".
func workingLabel(_ skills: [String]) -> String {
    "Working on " + skills.map { $0.replacingOccurrences(of: "_", with: " ") }.joined(separator: " and ")
}

extension AIMessage {
    /// `message` as the state shows it: each of its steps a part, then its text, its UI and the
    /// sources it cites. A call asks the person `userID` to allow it or to sign in only where
    /// `AgentMessage.asks` says it is theirs to answer. `startedAt` says when a call began, as
    /// this device saw it, and `timeout` how long the router waits for a call of a tool.
    init(
        _ message: AgentMessage,
        userID: String,
        agentID: String,
        startedAt: (_ id: String, _ status: ToolCallStatus, _ duration: TimeInterval?) -> Date? = { _, _, _ in nil },
        timeout: (_ tool: String) -> TimeInterval? = { _ in nil }
    ) {
        var parts: [MessagePart] = []
        for part in message.parts {
            switch part {
            case .reasoning(let round):
                let text = message.reasoningText(for: round).nonEmpty ?? round.preview.nonEmpty ?? round.summary ?? ""
                parts.append(
                    .reasoning(
                        .init(
                            id: round.id, text: text, isStreaming: round.isStreaming,
                            duration: round.durationMS.map { TimeInterval($0) / 1000 })))
            case .toolCall(let call):
                parts.append(
                    .tool(
                        ToolCall(
                            call, asksPerson: message.asks(userID, about: call, agentID: agentID), startedAt: startedAt,
                            timeout: timeout(call.name))))
            }
        }
        if !message.text.isEmpty {
            parts.append(.text(message.text))
        }
        if let ui = message.ui {
            parts.append(.ui(ui))
        }
        parts += MessagePart.sources(in: message.customData)
        self.init(
            id: message.id, role: message.role, text: message.text, isGenerating: message.isGenerating, parts: parts,
            attachments: message.attachments)
    }
}

extension ToolCall {
    /// A call as its step on a reply shows it. Its question and its sign-in show only when
    /// `asksPerson`: a card for somebody else, or on a message the agent did not write, offers
    /// nothing to answer. `timeout` is how long the router waits for it, when this device knows.
    init(
        _ call: ReplyStep.Tool, asksPerson: Bool,
        startedAt: (_ id: String, _ status: ToolCallStatus, _ duration: TimeInterval?) -> Date?,
        timeout: TimeInterval?
    ) {
        // A client tool waiting for its device to run it is, for the person, running.
        let status = call.status == "awaiting_client" ? .running : ToolCallStatus(rawValue: call.status)
        let displayTitle = call.displayTitle.nonBlank
        let title = displayTitle ?? Self.humanized(call.name)
        let summary = call.summary.nonBlank
        let duration = call.durationMS.flatMap { $0 >= 0 ? TimeInterval($0) / 1000 : nil }
        var approval: ToolApproval?
        var authorization: ToolAuthorization?
        if asksPerson {
            if let asked = call.approval {
                approval = ToolApproval(
                    id: call.id, title: asked.title, message: asked.message ?? "", reason: asked.reason.nonBlank,
                    allowTitle: asked.allowTitle ?? "Allow", declineTitle: asked.declineTitle ?? "Decline")
            } else if status == .awaitingApproval {
                approval = ToolApproval(id: call.id, title: title, message: summary ?? "")
            }
            if let signIn = call.authorization {
                let authStatus = signIn.status?.lowercased()
                let isRetryableFailure =
                    (status == .cancelled || status == .failed)
                    && (authStatus == "failed"
                        || authStatus == "expired"
                        || (authStatus == nil
                            && (summary == "The sign-in did not go through" || summary == "The sign-in expired")))
                authorization = ToolAuthorization(
                    id: call.id, title: signIn.title, providerName: signIn.providerName, message: signIn.message ?? "",
                    url: signIn.launchURL, connectTitle: signIn.connectTitle, declineTitle: signIn.declineTitle,
                    failed: isRetryableFailure, canRetry: isRetryableFailure)
            } else if status == .awaitingAuthorization {
                authorization = ToolAuthorization(
                    id: call.id, title: displayTitle ?? "Connect account", message: summary ?? "")
            }
        }
        self.init(
            id: call.id, name: call.name, title: title, status: status, detail: summary == title ? nil : summary,
            startedAt: startedAt(call.id, status, duration), duration: duration, approval: approval,
            authorization: authorization, timeout: timeout)
    }

    /// A call as the session's socket last reported it, while the agent works on an answer.
    init(_ state: ToolCallState, startedAt: Date) {
        let status: ToolCallStatus =
            switch state.status {
            case .inProgress: .running
            case .waiting: .awaitingApproval
            case .success: .completed
            case .failed: .failed
            case .cancelled: .cancelled
            default: ToolCallStatus(rawValue: state.status.rawValue)
            }
        let base = state.displayTitle.nonBlank ?? Self.humanized(state.tool)
        let progress = state.status.isFinished ? nil : state.progress.nonBlank
        var detail: String?
        if (state.status == .failed || state.status == .cancelled), let error = state.error.nonBlank {
            detail = error
        } else if let progress, progress != base {
            detail = base
        }
        self.init(
            id: state.id, name: state.tool, title: progress ?? base, status: status, detail: detail,
            startedAt: startedAt,
            duration: state.durationMS > 0 || state.status.isFinished ? TimeInterval(state.durationMS) / 1000 : nil)
    }

    /// The calls of the agent's latest answer, every turn of it since the person last spoke, while
    /// the agent is still on it, and none once it is done. A call first seen here is taken to have
    /// begun as long ago as it has run, on this device's clock, which is kept in `startedAt`.
    static func active(in turns: [Turn], isActive: Bool, startedAt: inout [String: Date], now: Date) -> [ToolCall] {
        let answer = turns.reversed().prefix { $0.speaker.isAgent }.reversed().flatMap(\.toolCalls)
        for call in answer where startedAt[call.id] == nil {
            startedAt[call.id] = now.addingTimeInterval(-TimeInterval(max(0, call.durationMS)) / 1000)
        }
        guard isActive else { return [] }
        return answer.map { ToolCall($0, startedAt: startedAt[$0.id] ?? now) }
    }

    /// The calls of the agent's latest answer in `conversation`, every turn of it since the person
    /// last spoke, while the agent works on them: all of them until it starts to talk, then those
    /// `shown(_:saying:)` keeps, and none once the answer is done. What the chat and the voice
    /// screen show. The turns in `earlier` are left out, such as those said before a call. A call
    /// first seen here is taken to have begun as long ago as it has run, on this device's clock,
    /// which is kept in `startedAt`: pass the same one each time.
    public static func latestAnswer(
        in conversation: Conversation, excluding earlier: Set<String> = [], startedAt: inout [String: Date],
        now: Date = Date()
    ) -> [ToolCall] {
        let turns = earlier.isEmpty ? conversation.turns : conversation.turns.filter { !earlier.contains($0.id) }
        let answer = turns.reversed().prefix { $0.speaker.isAgent }
        let isActive = conversation.state.isAnswering || answer.contains { !$0.isDone }
        let calls = active(in: turns, isActive: isActive, startedAt: &startedAt, now: now)
        return shown(calls, saying: answer.map(\.text).joined())
    }

    /// The calls in `calls` that still show once the agent has said `text`: all of them while it
    /// has said nothing, then only those running or waiting on the person, and sign-ins they can
    /// retry, and with `keepingFailures` those that failed, which say what went wrong. The agent
    /// has moved on from the rest once it talks.
    public static func shown(_ calls: [ToolCall], saying text: String, keepingFailures: Bool = false) -> [ToolCall] {
        guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return calls }
        return calls.filter {
            $0.isRunning || $0.authorization?.canRetry == true || (keepingFailures && $0.status == .failed)
        }
    }
}

extension MessagePart.UI {
    /// The custom field of a message that holds its UI.
    static let customDataKey = "ai_ui"
    /// The newest version of the `ai_ui` field this SDK reads.
    static let supportedVersion = 1

    /// The UI a message carries in its custom data (`ai_ui`), or nil for none this SDK reads or
    /// one with nothing in it yet. A program's text is the content as it is; JSON is the content
    /// as JSON text.
    init?(customData: [String: RawJSON]) {
        guard case .dictionary(let fields)? = customData[Self.customDataKey],
            let format = fields["format"]?.stringValue, !format.isEmpty,
            let value = fields["content"], value != .nil
        else { return nil }
        // A field newer than this SDK can lay its UI out differently.
        if let fieldVersion = fields["v"]?.numberValue, fieldVersion > Double(Self.supportedVersion) {
            return nil
        }
        let content: String
        if case .string(let text) = value {
            content = text
        } else if let data = try? JSONEncoder().encode(value) {
            content = String(decoding: data, as: UTF8.self)
        } else {
            return nil
        }
        guard content.nonBlank != nil else { return nil }
        self.init(
            format: format, content: content, isStreaming: fields["status"]?.stringValue == "streaming",
            version: fields["version"]?.stringValue.nonBlank)
    }
}

extension MessagePart {
    /// The sources a reply cites, as the router keeps them in its `support_message`: each once,
    /// and only an `http` or `https` page.
    static func sources(in customData: [String: RawJSON]) -> [MessagePart] {
        guard case .array(let entries)? = customData["support_message"]?.dictionaryValue?["sources"] else { return [] }
        var seen: Set<String> = []
        return entries.enumerated().compactMap { index, entry in
            guard let fields = entry.dictionaryValue,
                let link = fields["url"]?.stringValue?.trimmingCharacters(in: .whitespaces),
                let url = URL(string: link), ["http", "https"].contains(url.scheme?.lowercased()), url.host != nil
            else { return nil }
            let id = fields["id"]?.stringValue.nonBlank ?? "source-\(index)"
            guard seen.insert(id).inserted else { return nil }
            return .source(
                Source(
                    id: id, title: fields["title"]?.stringValue.nonBlank ?? link, url: url,
                    citation: fields["citation"]?.stringValue.nonBlank))
        }
    }
}

extension Optional where Wrapped == String {
    /// The text, or nil for none or only spaces.
    package var nonBlank: String? {
        guard let self, !self.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        return self
    }

    /// The text, or nil for none or empty.
    var nonEmpty: String? {
        guard let self, !self.isEmpty else { return nil }
        return self
    }
}

extension String {
    /// The text, or nil for only spaces.
    package var nonBlank: String? { Optional(self).nonBlank }
}
