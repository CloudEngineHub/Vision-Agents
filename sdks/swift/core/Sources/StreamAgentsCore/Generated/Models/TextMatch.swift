import Foundation
import StreamCore

/// A full-text match, Stream's $q.
final class TextMatch: Sendable, Encodable {
    /// Quoted phrases and bare words both work, and punctuation is taken rather than refused.
    let q: String

    init(q: String) {
        self.q = q
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encode(q, forKey: .q)
    }

}
