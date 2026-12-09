import Foundation
import StreamCore

final class VideoSource: Sendable, Encodable {
    /// How many frames to sample, evenly spaced across the clip. Default 8.
    let maxFrames: Int?
    /// Public HTTPS URL or base64 video data URI, such as data:video/mp4;base64,.... An MP4, MOV, 3GP, MKV or WebM file, at most 50 MB either way. The router fetches a URL itself, and refuses one that resolves to a private or loopback address.
    let url: String

    init(maxFrames: Int? = nil, url: String) {
        self.maxFrames = maxFrames
        self.url = url
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: StringCodingKey.self)
        try container.encodeIfPresent(maxFrames, forKey: .maxFrames)
        try container.encode(url, forKey: .url)
    }

}
