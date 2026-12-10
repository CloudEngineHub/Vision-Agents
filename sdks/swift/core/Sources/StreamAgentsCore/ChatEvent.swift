import Foundation
import StreamCore

/// What Stream Chat sends over its socket, as its v2 connect writes it: custom data nested under
/// `custom`, as the message's and each attachment's, and timestamps in nanoseconds.
///
/// The frame is kept whole, so a type this SDK does not read still decodes, and is skipped where
/// it is handed on.
struct ChatEvent: Sendable {
    let type: String
    private let fields: [String: RawJSON]

    /// Nil for a frame that is not a JSON object with a type.
    init?(_ data: Data) {
        guard let fields = try? JSONDecoder().decode([String: RawJSON].self, from: data),
            let type = fields["type"]?.stringValue
        else { return nil }
        self.type = type
        self.fields = fields
    }

    /// The channel it is about, `type:id`, or empty.
    var cid: String { fields["cid"]?.stringValue ?? "" }

    /// The connection a `connection.ok` names, which a channel is watched with.
    var connectionID: String { fields["connection_id"]?.stringValue ?? "" }

    /// The message a `message.*` event carries, as it is now.
    var message: ChannelMessage? { fields["message"]?.dictionaryValue.flatMap(ChannelMessage.init) }

    /// Whether a `message.deleted` removed the message for good rather than marking it deleted.
    var isHardDelete: Bool { fields["hard_delete"]?.boolValue == true }

    /// What a `connection.error` says went wrong.
    var failure: HTTPFailure {
        let error = fields["error"]?.dictionaryValue ?? [:]
        return HTTPFailure(streamChat: error, status: Self.int(error["StatusCode"]) ?? 0, requestID: "")
    }

    static func int(_ value: RawJSON?) -> Int? {
        value?.numberValue.flatMap { Int(exactly: $0) }
    }
}

/// A message of a Stream Chat channel, as much of it as a conversation with an agent shows.
struct ChannelMessage: Sendable, Equatable {
    let id: String
    let text: String
    /// Who wrote it, the author's user id.
    let authorID: String
    /// Marked deleted: a message deleted for good is gone instead.
    let isDeleted: Bool
    /// A reply in a thread the channel does not show.
    let isThreadReply: Bool
    /// Written by somebody shadow banned: Stream sends it, and Stream Chat's own client hides it.
    let isShadowed: Bool
    /// When Stream last changed it, in nanoseconds since 1970: its `updated_at`, or its
    /// `deleted_at` once deleted, since deleting it leaves `updated_at` as it was. Nil when it
    /// carries neither.
    let changedAt: Double?
    /// The message's custom data, such as the router's `ai_generated` and `generating`.
    let custom: [String: RawJSON]
    let attachments: [Attachment]

    /// One of a message's attachments: its type, and every other field, its custom data's beside
    /// the rest, as Stream Chat's own client keeps it.
    struct Attachment: Sendable, Equatable {
        let type: String
        let payload: [String: RawJSON]
    }

    /// Nil for one with no id.
    init?(_ json: [String: RawJSON]) {
        guard let id = json["id"]?.stringValue, !id.isEmpty else { return nil }
        self.id = id
        text = json["text"]?.stringValue ?? ""
        authorID = json["user"]?.dictionaryValue?["id"]?.stringValue ?? ""
        let deletedAt: Bool =
            switch json["deleted_at"] {
            case nil, .nil?: false
            default: true
            }
        isDeleted = deletedAt || json["type"]?.stringValue == "deleted"
        isThreadReply = !(json["parent_id"]?.stringValue ?? "").isEmpty && json["show_in_channel"]?.boolValue != true
        isShadowed = json["shadowed"]?.boolValue == true
        changedAt = [json["updated_at"]?.numberValue, json["deleted_at"]?.numberValue].compactMap { $0 }.max()
        custom = json["custom"]?.dictionaryValue ?? [:]
        attachments = (json["attachments"]?.arrayValue ?? []).compactMap { attachment in
            guard var fields = attachment.dictionaryValue else { return nil }
            let type = fields.removeValue(forKey: "type")?.stringValue ?? ""
            if case .dictionary(let custom)? = fields.removeValue(forKey: "custom") {
                fields.merge(custom) { known, _ in known }
            }
            return Attachment(type: type, payload: fields)
        }
    }

    /// The messages of a channel query's answer, oldest first, as Stream lists them.
    static func page(_ answer: Data) throws -> [ChannelMessage] {
        guard let fields = try? JSONDecoder().decode([String: RawJSON].self, from: answer) else {
            throw AgentsError.unreadable("Stream Chat's channel is not JSON")
        }
        return (fields["messages"]?.arrayValue ?? []).compactMap { $0.dictionaryValue.flatMap(ChannelMessage.init) }
    }
}

/// A channel's id as Stream Chat names it, `type:id`.
struct ChannelID: Sendable, Hashable {
    let type: String
    let id: String

    var rawValue: String { "\(type):\(id)" }

    /// Throws `AgentsError.configuration` for one that is not `type:id`.
    init(_ cid: String) throws {
        let parts = cid.split(separator: ":", maxSplits: 1, omittingEmptySubsequences: false)
        guard parts.count == 2, !parts[0].isEmpty, !parts[1].isEmpty, !parts.contains(where: { $0 == "." || $0 == ".." })
        else {
            throw AgentsError.configuration("\"\(cid)\" is not a Stream Chat channel, such as agent:conversation-1")
        }
        type = String(parts[0])
        id = String(parts[1])
    }
}

extension HTTPFailure {
    /// What Stream Chat says went wrong, in the body it fails a request with and in the `error`
    /// of a `connection.error`: `{"code": 40, "message": "...", "StatusCode": 401, "more_info": ...}`.
    /// `code` is Stream's number as text, such as `40` for an expired token.
    init(streamChat error: [String: RawJSON], status: Int, requestID: String) {
        let message = error["message"]?.stringValue ?? ""
        self.init(
            status: status,
            message: message.isEmpty ? HTTPURLResponse.localizedString(forStatusCode: status) : message,
            code: ChatEvent.int(error["code"]).map(String.init) ?? "", docURL: error["more_info"]?.stringValue ?? "",
            requestID: requestID)
    }

    /// Stream's code for a token that has expired, which a fresh one gets past.
    static let expiredToken = "40"

    /// Whether asking again cannot help: a 4xx other than a rate limit. An expired token is one,
    /// unless it is renewed.
    var isRefusal: Bool { (400..<500).contains(status) && status != 429 }
}
