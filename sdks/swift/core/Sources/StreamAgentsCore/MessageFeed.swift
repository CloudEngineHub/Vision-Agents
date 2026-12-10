import Combine
import Foundation
import StreamCore
import SwiftUI
import UIKit

/// What a session's conversation holds, as the router keeps it: the Stream Chat channel the
/// session is kept in, or, for an incognito session, which keeps none, its turns, as its socket
/// carries them, gone once it closes. `AgentSessionState` shows it.
///
/// The router writes the conversation into the channel: the person's question, then the reply,
/// with its steps (each round of reasoning and each tool call). The feed reads the channel's
/// messages, each reply with the whole of its thinking and, while it is written, the UI the
/// session's socket streamed for it.
@MainActor
final class MessageFeed {
    /// The session the conversation is with. Closing it stays its owner's.
    let session: AgentSession

    /// The session's channel, or nil for an incognito session.
    private let channel: ChatChannel?
    /// What the observer was last told, which a tool call's answer reads the call from.
    private(set) var messages: [AgentMessage] = []
    /// Each reply's UI as the session's socket streams it, which shows before the channel catches
    /// up.
    private var liveUI = LiveUI()
    /// Hears the messages, and whether there are older ones, each time they change.
    private var observer: (([AgentMessage], _ hasOlderMessages: Bool) -> Void)?
    /// An incognito session as its socket last left it.
    private var unkept = (conversation: Conversation(), approvals: [ToolApprovalRequest](), isConnected: false)
    private var following: Set<AnyCancellable> = []

    /// Opens the session's channel, unless it is incognito, and follows it and the session.
    init(_ session: AgentSession) async throws {
        self.session = session
        channel = session.session.conversationID.isEmpty ? nil : try await session.chat()
        channel?.changed = { [weak self] in self?.publish() }
        follow()
    }

    /// Hands `observer` what the conversation holds, now and each time it changes.
    func observe(_ observer: @escaping ([AgentMessage], _ hasOlderMessages: Bool) -> Void) {
        self.observer = observer
        publish()
    }

    /// Loads the channel's messages before the oldest one loaded.
    func loadOlderMessages() async throws {
        try await channel?.loadOlderMessages()
    }

    /// Why the session's channel stopped following the conversation, until it follows it again.
    /// The observer is told each time it changes.
    var failure: AgentsError? { channel?.failure }

    /// Answers a tool call's question from the card that shows it. A call the router holds
    /// itself, such as a connector's that asks first, and a card the channel kept from before
    /// this session's socket opened, name a call the socket was never asked, so the answer
    /// carries what the agent's reply shows of it. Only the agent's own reply is read: anybody
    /// else in the channel can post a step under a real call's id, with arguments they chose.
    /// Throws when no reply of the agent's shows the call waiting and the session holds none by
    /// its id, so the card can be answered again.
    func decide(_ id: String, allowed: Bool) async throws {
        if let shown = Self.shown(id, in: messages, agentID: session.session.agentID) {
            return try await session.decide(shown, allowed: allowed)
        }
        guard session.approvals.contains(where: { $0.id == id }) else {
            throw AgentsError.configuration("no reply of the agent's shows tool call \(id) waiting for an answer")
        }
        try await session.decide(id, allowed: allowed)
    }

    /// Tool call `id` as the newest of the agent's replies in `messages` that shows it waiting
    /// for the person shows it, or nil.
    static func shown(_ id: String, in messages: [AgentMessage], agentID: String) -> ShownToolCall? {
        guard !agentID.isEmpty else { return nil }
        for message in messages.reversed() where message.writtenBy == agentID {
            guard let step = message.parts.lazy.compactMap(\.toolCall)
                .first(where: { $0.id == id && $0.status == "awaiting_approval" })
            else { continue }
            return ShownToolCall(
                id: step.id, name: step.name, arguments: step.arguments,
                writtenBy: message.writtenBy, targetUserID: step.targetUserID ?? "", requestID: message.requestID,
                turnID: message.turnID)
        }
        return nil
    }

    /// The page to sign in at for the connector call `id`, as the newest message that asks the
    /// user `Backend.setUser` named to sign in for it shows it (`AgentMessage.asks`), or nil when
    /// none does.
    func signIn(_ id: String) -> URL? {
        Self.signIn(id, in: messages, agentID: session.session.agentID, userID: session.backend.user?.id ?? "")
    }

    /// Declines the sign-in the connector call `id` waits on. Throws when no message asks the
    /// user to sign in for it, so the card can be answered again.
    func declineLogin(_ id: String) async throws {
        guard signIn(id) != nil else {
            throw AgentsError.configuration("no reply of the agent's shows tool call \(id) waiting for you to sign in")
        }
        try await session.declineLogin(id)
    }

    /// The page to sign in at for call `id`, with its handoff token, as the newest message in
    /// `messages` that asks `userID` to sign in for it shows it, or nil.
    static func signIn(_ id: String, in messages: [AgentMessage], agentID: String, userID: String) -> URL? {
        for message in messages.reversed() {
            guard let step = message.parts.lazy.compactMap(\.toolCall)
                .first(where: { $0.id == id && $0.status == "awaiting_authorization" }),
                message.asks(userID, about: step, agentID: agentID),
                let launchURL = step.authorization?.launchURL
            else { continue }
            return launchURL
        }
        return nil
    }

    /// Whether the agent couldn't write its reply: the model, or the speech-to-speech model on a
    /// call, failed. That leaves nothing in the channel; only the session says so.
    static func couldNotAnswer(_ event: AgentEvent) -> Bool {
        ["llm", "sts"].contains(event.string("context"))
    }

    /// Maximum size accepted by the router for an inline audio attachment (8 MiB).
    private nonisolated static let maxAudioBytes = 8 * 1024 * 1024

    /// Known audio file extensions and their MIME types.
    private nonisolated static let audioMimeTypes: [String: String] = [
        "m4a": "audio/mp4",
        "mp3": "audio/mpeg",
        "wav": "audio/wav",
        "aac": "audio/aac",
        "ogg": "audio/ogg",
        "oga": "audio/ogg",
        "opus": "audio/opus",
        "webm": "audio/webm",
        "caf": "audio/x-caf",
        "flac": "audio/flac",
    ]

    /// Whether `file` has a recognized audio file extension.
    nonisolated static func isAudioFile(_ file: URL) -> Bool {
        audioMimeTypes[file.pathExtension.lowercased()] != nil
    }

    /// Encodes local attachment URLs for `Responses.create`: images as JPEG data URIs (at most
    /// 1280 pixels on their longest side) and at most one audio clip as a base64 data URI (up to
    /// 8 MiB). Throws for an unsupported file or more than one audio attachment.
    @concurrent nonisolated static func attachments(_ files: [URL]) async throws -> (
        images: [ImageSource], audio: AudioInput?
    ) {
        var images: [ImageSource] = []
        var audio: AudioInput?
        for file in files {
            if let mimeType = audioMimeTypes[file.pathExtension.lowercased()] {
                guard audio == nil else {
                    throw AgentsError.configuration("at most one audio clip can be attached per message")
                }
                let data: Data
                do {
                    data = try Data(contentsOf: file)
                } catch {
                    throw AgentsError.configuration("\(file.lastPathComponent) could not be read")
                }
                guard data.count <= maxAudioBytes else {
                    throw AgentsError.configuration("\(file.lastPathComponent) exceeds the 8 MiB audio limit")
                }
                audio = AudioInput(url: "data:\(mimeType);base64," + data.base64EncodedString())
            } else {
                guard let image = UIImage(contentsOfFile: file.path),
                    let jpeg = resized(image, longestSide: 1280).jpegData(compressionQuality: 0.7)
                else {
                    throw AgentsError.configuration(
                        "\(file.lastPathComponent) is not a supported image or audio file")
                }
                images.append(ImageSource(url: "data:image/jpeg;base64," + jpeg.base64EncodedString()))
            }
        }
        return (images, audio)
    }

    /// Each file as an image for the model, a JPEG data URI at most 1280 pixels on its longest
    /// side: a phone has nowhere public to put a photo, and one straight off the camera is
    /// several megabytes, more than a model needs to read it. Throws for a file that is not an
    /// image.
    @concurrent nonisolated static func images(_ files: [URL]) async throws -> [ImageSource] {
        try files.map { file in
            guard let image = UIImage(contentsOfFile: file.path),
                let jpeg = resized(image, longestSide: 1280).jpegData(compressionQuality: 0.7)
            else {
                throw AgentsError.configuration("\(file.lastPathComponent) is not a photo: the agent takes only photos")
            }
            return ImageSource(url: "data:image/jpeg;base64," + jpeg.base64EncodedString())
        }
    }

    private nonisolated static func resized(_ image: UIImage, longestSide: CGFloat) -> UIImage {
        let scale = min(1, longestSide / max(image.size.width, image.size.height))
        let size = CGSize(width: (image.size.width * scale).rounded(), height: (image.size.height * scale).rounded())
        let format = UIGraphicsImageRendererFormat.default()
        format.scale = 1
        return UIGraphicsImageRenderer(size: size, format: format).image { _ in
            image.draw(in: CGRect(origin: .zero, size: size))
        }
    }

    private func follow() {
        // Published from the main actor, which is where the session changes. Each comes before
        // the session holds it, so the value handed over is what is read.
        session.$conversation
            .sink { [weak self] conversation in MainActor.assumeIsolated { self?.changed(conversation) } }
            .store(in: &following)
        guard channel == nil else { return }
        Publishers.CombineLatest3(session.$conversation, session.$approvals, session.$isConnected)
            .sink { [weak self] conversation, approvals, isConnected in
                MainActor.assumeIsolated {
                    self?.unkept = (conversation, approvals, isConnected)
                    self?.publish()
                }
            }
            .store(in: &following)
    }

    /// Tells the observer what the conversation holds: the channel's messages, each reply with the
    /// whole of its thinking and, while it is written, the UI the socket streamed for it, and
    /// whether there are older ones. An incognito session's messages are its turns.
    private func publish() {
        guard let observer else { return }
        guard let channel else {
            messages = TurnMessage.messages(
                of: unkept.conversation, approvals: unkept.approvals, userID: session.backend.user?.id ?? "",
                isConnected: unkept.isConnected
            ).map(AgentMessage.init)
            observer(messages, false)
            return
        }
        let shown = channel.state.messages.filter { !$0.isDeleted && !$0.isShadowed }
        let live = liveUI.overlay(shown.map { (id: $0.id, custom: $0.custom) })
        messages = shown.map { AgentMessage($0, reasoning: channel.state.reasoning, customData: live[$0.id]) }
        observer(messages, !channel.state.hasLoadedAllPrevious)
    }

    /// Takes in the UI the socket streamed.
    private func changed(_ conversation: Conversation) {
        if channel != nil, liveUI.observe(conversation) {
            // A reply's UI grows a statement at a time: the reply makes room for each, and its
            // text gives way to the UI, rather than jumping.
            withAnimation(UIAccessibility.isReduceMotionEnabled ? nil : .easeInOut(duration: 0.35)) {
                publish()
            }
        }
    }
}
