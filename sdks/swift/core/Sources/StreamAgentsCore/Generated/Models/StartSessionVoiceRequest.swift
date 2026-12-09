import Foundation
import StreamCore

final class StartSessionVoiceRequest: Sendable, Encodable {
    /// An existing Stream call for the agent to join, by its type and id.
    let call: SessionCall?

    init(call: SessionCall? = nil) {
        self.call = call
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(call, forKey: .call)
    }

}
