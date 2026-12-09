import Foundation
import StreamCore

/// A window of time: $gte is its start, which it holds, and $lt its end, which it does not. Either may be left out, and $gte is before $lt.
final class TimeWindow: Sendable, Encodable {
    let gte: Date?
    let lt: Date?

    init(gte: Date? = nil, lt: Date? = nil) {
        self.gte = gte
        self.lt = lt
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(gte, forKey: .gte)
        try container.encodeIfPresent(lt, forKey: .lt)
    }

}
