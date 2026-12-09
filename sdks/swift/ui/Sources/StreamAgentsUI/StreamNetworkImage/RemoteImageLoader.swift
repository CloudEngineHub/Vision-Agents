//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import CoreGraphics
import Foundation
import ImageIO

/// Loads remote images safely: one download per URL and `maxDownloads` at a time, streaming with
/// a `maxBytes` cap, decoded off the main thread at no more than `maxPixelSize`, and kept in a
/// small in-memory LRU cache. A download stops once no caller waits for it, and a URL that failed
/// isn't retried for `failureLifetime`.
@available(iOS 15.0, macOS 12.0, *)
@MainActor
package final class RemoteImageLoader {
    package typealias Fetch = @Sendable (_ url: URL, _ maxBytes: Int) async throws -> Data

    package static let shared = RemoteImageLoader()
    package static let maxFailures = 256

    package let maxPixelSize: Int
    package let maxBytes: Int
    package let costLimit: Int
    package let maxDownloads: Int
    package let failureLifetime: TimeInterval
    private let fetch: Fetch
    private var images: [URL: CGImage] = [:]
    private var recentlyUsed: [URL] = []
    private var cost = 0
    private var loads: [URL: Load] = [:]
    private var queued: [URL] = []
    private var downloading = 0
    private var failures: [URL: TimeInterval] = [:]
    private var lastID = 0

    private struct Load {
        let id: Int
        var task: Task<Void, Never>?
        var waiters: [Int: CheckedContinuation<CGImage?, Never>] = [:]
    }

    package init(
        maxPixelSize: Int = 1200,
        maxBytes: Int = 20_000_000,
        costLimit: Int = 64 * 1024 * 1024,
        maxDownloads: Int = 4,
        failureLifetime: TimeInterval = 300,
        fetch: @escaping Fetch = { try await RemoteImageLoader.download($0, maxBytes: $1) }
    ) {
        self.maxPixelSize = maxPixelSize
        self.maxBytes = maxBytes
        self.costLimit = costLimit
        self.maxDownloads = max(1, maxDownloads)
        self.failureLifetime = failureLifetime
        self.fetch = fetch
    }

    package nonisolated static func url(from string: String?) -> URL? {
        guard let string, let url = URL(string: string),
              let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https"
        else {
            return nil
        }
        return url
    }

    package func cachedImage(for url: URL) -> CGImage? {
        guard let image = images[url] else { return nil }
        markUsed(url)
        return image
    }

    package func hasFailed(_ url: URL) -> Bool {
        guard let failed = failures[url] else { return false }
        if ProcessInfo.processInfo.systemUptime - failed < failureLifetime { return true }
        failures[url] = nil
        return false
    }

    /// Returns the image, or `nil` when loading fails or the calling task is cancelled.
    package func image(for url: URL) async -> CGImage? {
        if let image = cachedImage(for: url) { return image }
        guard !hasFailed(url), !Task.isCancelled else { return nil }
        let waiter = nextID()
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                wait(for: url, waiter: waiter, continuation: continuation)
            }
        } onCancel: {
            _ = Task { @MainActor in self.stopWaiting(for: url, waiter: waiter) }
        }
    }

    private func nextID() -> Int {
        lastID += 1
        return lastID
    }

    private func wait(for url: URL, waiter: Int, continuation: CheckedContinuation<CGImage?, Never>) {
        if loads[url] == nil {
            loads[url] = Load(id: nextID())
            queued.append(url)
        }
        loads[url]?.waiters[waiter] = continuation
        startQueuedLoads()
    }

    private func stopWaiting(for url: URL, waiter: Int) {
        guard let continuation = loads[url]?.waiters.removeValue(forKey: waiter) else { return }
        continuation.resume(returning: nil)
        guard loads[url]?.waiters.isEmpty == true else { return }
        loads[url]?.task?.cancel()
        loads[url] = nil
        queued.removeAll { $0 == url }
    }

    private func startQueuedLoads() {
        while downloading < maxDownloads, !queued.isEmpty {
            let url = queued.removeFirst()
            guard let load = loads[url], load.task == nil else { continue }
            downloading += 1
            let id = load.id
            loads[url]?.task = Task { await self.download(url, id: id) }
        }
    }

    private func download(_ url: URL, id: Int) async {
        let fetch = self.fetch
        let maxPixelSize = self.maxPixelSize
        let maxBytes = self.maxBytes
        let work = Task.detached(priority: .utility) { () -> CGImage? in
            guard let data = try? await fetch(url, maxBytes), data.count <= maxBytes else { return nil }
            return Self.downsample(data, maxPixelSize: maxPixelSize)
        }
        let image = await withTaskCancellationHandler {
            await work.value
        } onCancel: {
            work.cancel()
        }
        downloading -= 1
        finish(url, id: id, image: image)
        startQueuedLoads()
    }

    // Hands the image to the callers still waiting. A load they all left was cancelled, which is
    // no failure.
    private func finish(_ url: URL, id: Int, image: CGImage?) {
        guard let load = loads[url], load.id == id else { return }
        loads[url] = nil
        if let image {
            store(image, for: url)
        } else {
            rememberFailure(url)
        }
        for continuation in load.waiters.values {
            continuation.resume(returning: image)
        }
    }

    private func rememberFailure(_ url: URL) {
        failures[url] = ProcessInfo.processInfo.systemUptime
        if failures.count > Self.maxFailures, let oldest = failures.min(by: { $0.value < $1.value })?.key {
            failures[oldest] = nil
        }
    }

    package nonisolated static func downsample(_ data: Data, maxPixelSize: Int) -> CGImage? {
        guard let source = CGImageSourceCreateWithData(data as CFData, [kCGImageSourceShouldCache: false] as CFDictionary) else {
            return nil
        }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: maxPixelSize
        ]
        return CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
    }

    // The server could send any amount: the download stops as soon as it would go over `maxBytes`,
    // or before it starts when the server says it would.
    package nonisolated static func download(_ url: URL, maxBytes: Int, session: URLSession = .shared) async throws -> Data {
        let (bytes, response) = try await session.bytes(from: url)
        if let response = response as? HTTPURLResponse, !(200..<300).contains(response.statusCode) {
            throw URLError(.badServerResponse)
        }
        guard response.expectedContentLength <= Int64(maxBytes) else {
            throw URLError(.dataLengthExceedsMaximum)
        }
        var data = Data()
        if response.expectedContentLength > 0 {
            data.reserveCapacity(Int(response.expectedContentLength))
        }
        for try await byte in bytes {
            guard data.count < maxBytes else {
                throw URLError(.dataLengthExceedsMaximum)
            }
            data.append(byte)
        }
        return data
    }

    private static func cost(of image: CGImage) -> Int {
        image.bytesPerRow * image.height
    }

    private func store(_ image: CGImage, for url: URL) {
        let imageCost = Self.cost(of: image)
        guard imageCost <= costLimit else { return }
        if let previous = images.updateValue(image, forKey: url) {
            cost -= Self.cost(of: previous)
        }
        cost += imageCost
        markUsed(url)
        while cost > costLimit, let oldest = recentlyUsed.first {
            recentlyUsed.removeFirst()
            if let removed = images.removeValue(forKey: oldest) {
                cost -= Self.cost(of: removed)
            }
        }
    }

    private func markUsed(_ url: URL) {
        if let index = recentlyUsed.lastIndex(of: url) {
            if index == recentlyUsed.count - 1 { return }
            recentlyUsed.remove(at: index)
        }
        recentlyUsed.append(url)
    }
}

@available(iOS 15.0, macOS 12.0, *)
extension RemoteImageLoader: NetworkImageLoader {
    func image(from url: URL) async throws -> CGImage {
        guard let image = await image(for: url) else {
            throw URLError(.cannotDecodeContentData)
        }
        return image
    }
}
