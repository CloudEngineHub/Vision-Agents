import Foundation
import StreamCore

struct ImageSourcePayloadDetail: RawRepresentable, Encodable, Hashable, Sendable {
    let rawValue: String

    init(rawValue: String) {
        self.rawValue = rawValue
    }

    static let auto = ImageSourcePayloadDetail(rawValue: "auto")
    static let high = ImageSourcePayloadDetail(rawValue: "high")
    static let low = ImageSourcePayloadDetail(rawValue: "low")
}

final class ImageSourcePayload: Sendable, Encodable {
    let detail: ImageSourcePayloadDetail?
    /// Absolute HTTP(S) URL or base64 image data URI.
    let url: String

    init(detail: ImageSourcePayloadDetail? = nil, url: String) {
        self.detail = detail
        self.url = url
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(detail, forKey: .detail)
        try container.encode(url, forKey: .url)
    }

}
