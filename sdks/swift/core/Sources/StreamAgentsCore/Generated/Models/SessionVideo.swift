import Foundation
import StreamCore

final class SessionVideo: Sendable, Codable {
    /// Number of recent frames captured for a visual task. Default one.
    let maxFrames: Int?
    /// Track or processor source. Omitted requires one unambiguous available source.
    let source: String?

    init(maxFrames: Int? = nil, source: String? = nil) {
        self.maxFrames = maxFrames
        self.source = source
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: StringCodingKey.self)
        self.maxFrames = try container.decodeIfPresent(Int.self, forKey: .maxFrames)
        self.source = try container.decodeIfPresent(String.self, forKey: .source)
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(maxFrames, forKey: .maxFrames)
        try container.encodeIfPresent(source, forKey: .source)
    }

}
