import CoreGraphics
import Foundation

/// A type that loads and caches images.
@available(iOS 15.0, macOS 12.0, *)
protocol NetworkImageLoader: AnyObject, Sendable {
  /// Loads and returns the image from a given URL.
  func image(from url: URL) async throws -> CGImage
}

/// Bridges the nonisolated `NetworkImageLoader` environment default to `RemoteImageLoader.markdownImages`.
@available(iOS 15.0, macOS 12.0, *)
final class DefaultNetworkImageLoader: NetworkImageLoader, Sendable {
  static let shared = DefaultNetworkImageLoader()

  func image(from url: URL) async throws -> CGImage {
    try await RemoteImageLoader.markdownImages.image(from: url)
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension NetworkImageLoader where Self == DefaultNetworkImageLoader {
  /// The shared default network image loader.
  static var `default`: Self {
    .shared
  }
}

@available(iOS 15.0, macOS 12.0, *)
extension RemoteImageLoader {
  /// Loads the images in a reply's Markdown. A request asks for an image and times out after
  /// 15 s, a response stays in a disk cache, and a URL that failed loads again the next time a
  /// view asks for it.
  static let markdownImages = RemoteImageLoader(
    failureLifetime: 0,
    fetch: { try await RemoteImageLoader.download($0, maxBytes: $1, session: markdownImageSession) }
  )
}

private let markdownImageSession: URLSession = {
  let configuration = URLSessionConfiguration.default
  configuration.requestCachePolicy = .returnCacheDataElseLoad
  configuration.urlCache = URLCache(memoryCapacity: 10 * 1024 * 1024, diskCapacity: 100 * 1024 * 1024)
  configuration.timeoutIntervalForRequest = 15
  configuration.httpAdditionalHeaders = ["Accept": "image/*"]
  return URLSession(configuration: configuration)
}()
