import Foundation
import StreamCore

final class RewindSessionRequest: Sendable, Encodable {
    /// The response to carry on from. It is kept; everything after it is not.
    let responseId: String

    init(responseId: String) {
        self.responseId = responseId
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encode(responseId, forKey: .responseId)
    }

}
