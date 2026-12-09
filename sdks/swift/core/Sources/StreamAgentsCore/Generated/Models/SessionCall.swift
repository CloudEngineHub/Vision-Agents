import Foundation
import StreamCore

/// An existing Stream call for the agent to join, by its type and id.
final class SessionCall: Sendable, Encodable {
    /// The call id.
    let id: String
    /// The call type, such as default.
    let type: String

    init(id: String, type: String) {
        self.id = id
        self.type = type
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encode(id, forKey: .id)
        try container.encode(type, forKey: .type)
    }

}
