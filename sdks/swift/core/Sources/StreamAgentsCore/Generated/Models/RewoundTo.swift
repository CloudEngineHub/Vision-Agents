import Foundation
import StreamCore

final class RewoundTo: Sendable, Decodable {
    /// The message itself is hidden too.
    let inclusive: Bool
    /// The message the channel was rewound to. Every message after it is hidden.
    let messageId: String

    init(inclusive: Bool, messageId: String) {
        self.inclusive = inclusive
        self.messageId = messageId
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.inclusive = try container.decode(Bool.self, forKey: .inclusive)
        self.messageId = try container.decode(String.self, forKey: .messageId)
    }

}
