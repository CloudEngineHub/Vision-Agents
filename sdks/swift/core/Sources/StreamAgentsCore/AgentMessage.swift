import Foundation
import StreamCore

/// A message of a conversation with an agent as the router keeps it: one of the Stream Chat
/// channel the session is kept in, or, for an incognito session, which keeps none, one of its
/// turns. `MessageFeed` reads them, and `AIMessage` is what the state shows of one.
struct AgentMessage: Sendable {
    let id: String
    /// The agent's replies, which the router marks `ai_generated`, and the person's messages.
    let role: MessageRole
    let text: String
    let isGenerating: Bool
    /// The reply's steps, in the order they happened: each round of reasoning and each tool call.
    let parts: [ReplyStep]
    let attachments: [MessageAttachment]
    /// The UI the agent wrote for the reply. While the reply is written, the UI the session's
    /// socket streamed for it, which comes before the channel catches up.
    let ui: MessagePart.UI?
    /// The message's custom data as Stream Chat keeps it. An incognito session's turns hold only
    /// their UI.
    let customData: [String: RawJSON]

    /// Who wrote it, the author's user id. Empty for an incognito session's turns.
    let writtenBy: String
    /// Whether it is an incognito session's turn, which its own socket carried rather than a
    /// channel anybody in it can post to.
    let isTurn: Bool
    /// The request and the turn the reply was written for (its `support_runtime`), which answering
    /// a tool call it shows carries. Empty when it has none.
    let requestID: String
    let turnID: String
    /// Each reply's thinking in full, from the channel's live updates.
    private let reasoning: LiveReasoning
    /// The whole of each round of an incognito reply's thinking, by its step.
    private let thinking: [String: String]

    /// One of the channel's messages, with the UI the socket streamed for it while it is written
    /// in `customData`.
    init(_ message: ChannelMessage, reasoning: LiveReasoning, customData: [String: RawJSON]?) {
        self.init(
            id: message.id, text: message.text, extraData: message.custom, writtenBy: message.authorID,
            steps: message.attachments.map { (type: $0.type, payload: (try? JSONEncoder().encode($0.payload)) ?? Data()) },
            attachments: Self.files(of: message), reasoning: reasoning, customData: customData)
    }

    /// The images a message carries, then its files, read as Stream Chat's own client reads them:
    /// an image from `image`, `image_url` or `asset_url`, named by `title`, `fallback` or `name`,
    /// and a file from `asset_url`. One without its address is left out.
    static func files(of message: ChannelMessage) -> [MessageAttachment] {
        let images = message.attachments.filter { $0.type == "image" }.compactMap { image -> MessageAttachment? in
            let fields = image.payload
            guard let url = ["image", "image_url", "asset_url"].lazy.compactMap({ fields[$0]?.stringValue.flatMap(URL.init) }).first
            else { return nil }
            let name = ["title", "fallback", "name"].lazy.compactMap { fields[$0]?.stringValue }.first
            return .image(url, name: name?.trimmingCharacters(in: .whitespacesAndNewlines))
        }
        let files = message.attachments.filter { $0.type == "file" }.compactMap { file -> MessageAttachment? in
            let fields = file.payload
            guard let url = fields["asset_url"]?.stringValue.flatMap(URL.init) else { return nil }
            // Its author wrote it: a size no Int64 holds is unknown, rather than a trap.
            let size = fields["file_size"]?.numberValue.flatMap { Int64(exactly: $0.rounded()) } ?? 0
            return .file(url, name: fields["title"]?.stringValue, size: size, mimeType: fields["mime_type"]?.stringValue?.nonBlank)
        }
        return images + files
    }

    /// One of the channel's messages, by what it holds: its custom data, its author, and its
    /// attachments' types and payloads, of which the router's steps become `parts`.
    init(
        id: String, text: String, extraData: [String: RawJSON], writtenBy: String,
        steps: [(type: String, payload: Data)], attachments: [MessageAttachment] = [],
        reasoning: LiveReasoning = LiveReasoning(), customData: [String: RawJSON]? = nil
    ) {
        self.id = id
        role = LiveUI.isAgentReply(extraData) ? .assistant : .user
        self.text = text
        isGenerating = extraData["generating"]?.boolValue == true
        parts = ReplyStep.steps(from: steps)
        self.attachments = attachments
        ui = MessagePart.UI(customData: customData ?? extraData)
        self.customData = extraData
        self.writtenBy = writtenBy
        isTurn = false
        let runtime = extraData["support_runtime"]?.dictionaryValue
        requestID = runtime?["command_id"]?.stringValue ?? ""
        turnID = runtime?["turn_id"]?.stringValue ?? ""
        self.reasoning = reasoning
        thinking = [:]
    }

    /// One of an incognito session's, whose steps and thinking are its session's.
    init(_ message: TurnMessage) {
        id = message.id
        role = message.isAgentReply ? .assistant : .user
        text = message.text
        isGenerating = message.isGenerating
        parts = message.steps
        attachments = []
        ui = MessagePart.UI(customData: message.customData)
        customData = message.customData
        writtenBy = ""
        isTurn = true
        requestID = ""
        turnID = ""
        reasoning = LiveReasoning()
        thinking = message.reasoning
    }

    /// Whether `call`'s question, or sign-in, is for the person `userID` to answer here: the
    /// agent wrote the message, or the session's socket carried it, and the call waits for them,
    /// or for nobody named. Anybody in the channel can post a step under a real call's id.
    func asks(_ userID: String, about call: ReplyStep.Tool, agentID: String) -> Bool {
        guard isTurn || (!agentID.isEmpty && writtenBy == agentID) else { return false }
        return call.targetUserID == nil || call.targetUserID == userID
    }

    /// A stored step keeps only the opening of its thinking; the whole of it came with the live
    /// updates, while the reply was being written.
    func reasoningText(for step: ReplyStep.Reasoning) -> String? {
        thinking[step.id] ?? reasoning[message: id, step: step.id]
    }
}
