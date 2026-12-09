import SwiftUI

@available(iOS 15.0, macOS 12.0, *)
@MainActor final class NetworkImageModel: ObservableObject {
  @Published private(set) var source: ImageSource?
  @Published private(set) var image: NetworkImageState = .empty

  private var transaction = Transaction()
  private var imageLoader: NetworkImageLoader = RemoteImageLoader.markdownImages

  // MARK: Actions

  func sourceChanged(_ source: ImageSource?) async {
    guard source != self.source else { return }

    self.source = source

    if let source {
      await loadImage(source: source)
    }
  }

  func transactionChanged(_ transaction: Transaction) {
    self.transaction = transaction
  }

  func imageLoaderChanged(_ imageLoader: NetworkImageLoader) {
    self.imageLoader = imageLoader
  }

  private func loadImageFinished(_ cgImage: CGImage, scale: CGFloat) {
    withTransaction(transaction) {
      self.image = .success(
        image: Image(decorative: cgImage, scale: scale),
        idealSize: CGSize(
          width: CGFloat(cgImage.width) / scale,
          height: CGFloat(cgImage.height) / scale
        )
      )
    }
  }

  private func loadImageFailed(_: Error) {
    self.image = .failure
  }

  // MARK: Effects

  private func loadImage(source: ImageSource) async {
    do {
      let cgImage = try await imageLoader.image(from: source.url)
      loadImageFinished(cgImage, scale: source.scale)
    } catch {
      // A view that went away before its image came is no failure: it loads it again when it
      // comes back, unless it was handed another image meanwhile.
      guard !Task.isCancelled else {
        if self.source == source {
          self.source = nil
        }
        return
      }
      loadImageFailed(error)
    }
  }
}
