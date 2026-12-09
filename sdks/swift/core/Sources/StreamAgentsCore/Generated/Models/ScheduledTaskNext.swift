import Foundation
import StreamCore

final class ScheduledTaskNext: Sendable, Encodable {
    /// How long from now instead, an ISO 8601 duration: PT15M.
    let `in`: String?
    /// The next occurrence as the user's clock reads it, in the task's zone.
    let at: String?

    init(`in`: String? = nil, at: String? = nil) {
        self.`in` = `in`
        self.at = at
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(`in`, forKey: .`in`)
        try container.encodeIfPresent(at, forKey: .at)
    }

}
