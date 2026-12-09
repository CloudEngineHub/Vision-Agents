//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamAgentsUI
import SwiftUI

// An image the model links to, with a neutral placeholder and a failure state.
@available(iOS 17.0, macOS 14.0, *)
struct RemoteImage: View {
    let url: String?
    var contentMode: ContentMode = .fill
    var alt: String?
    @Environment(\.openUITheme) private var theme
    @Environment(\.openUIMediaURL) private var mediaURL
    @Environment(OpenUIRuntime.self) private var runtime: OpenUIRuntime?
    @State private var loaded: LoadedImage?
    @State private var failedURL: URL?

    private struct LoadedImage {
        let url: URL
        let image: CGImage
    }

    // A web link the model wrote or a tool returned, which the host lets load. Until the model
    // finishes writing the link, the view follows the response, to load it once it is complete.
    private var source: URL? {
        guard let url else { return nil }
        if let runtime, !runtime.allowsImageLink(url) {
            if runtime.isStreaming { _ = runtime.response }
            return nil
        }
        return RemoteImageLoader.url(from: url).flatMap(mediaURL)
    }

    var body: some View {
        if let resolved = source {
            let image = loaded?.url == resolved ? loaded?.image : RemoteImageLoader.shared.cachedImage(for: resolved)
            Group {
                if let image {
                    Image(decorative: image, scale: 1)
                        .resizable()
                        .aspectRatio(contentMode: contentMode)
                } else if failedURL == resolved {
                    placeholder(systemImage: "photo")
                } else {
                    placeholder(systemImage: nil)
                }
            }
            .task(id: resolved) {
                // Kept in the view, which the cache may evict it from while it shows.
                if let cached = RemoteImageLoader.shared.cachedImage(for: resolved) {
                    loaded = LoadedImage(url: resolved, image: cached)
                } else if let image = await RemoteImageLoader.shared.image(for: resolved) {
                    withAnimation(.easeInOut(duration: 0.2)) { loaded = LoadedImage(url: resolved, image: image) }
                } else if !Task.isCancelled {
                    failedURL = resolved
                }
            }
            .modifier(ImageAccessibility(alt: alt))
        } else {
            placeholder(systemImage: Self.isLinkPending(url, in: runtime) ? nil : "photo")
                .modifier(ImageAccessibility(alt: alt))
        }
    }

    // Whether the model may still be writing the link, which shows progress. A link it finished
    // that can't load, such as one the host turns down, shows the photo placeholder.
    @MainActor static func isLinkPending(_ url: String?, in runtime: OpenUIRuntime?) -> Bool {
        guard let url, let runtime, runtime.isStreaming else { return false }
        return !runtime.allowsImageLink(url)
    }

    private func placeholder(systemImage: String?) -> some View {
        ZStack {
            theme.colors.sunkenSurface
            if let systemImage {
                VStack(spacing: theme.spacing.xs) {
                    Image(systemName: systemImage)
                        .font(theme.fonts.bodyLarge)
                    if let alt, !alt.isEmpty {
                        Text(alt)
                            .font(theme.fonts.caption)
                            .lineLimit(2)
                            .multilineTextAlignment(.center)
                    }
                }
                .foregroundStyle(theme.colors.textTertiary)
                .padding(theme.spacing.s)
            } else {
                ProgressView()
            }
        }
    }
}

@available(iOS 17.0, macOS 14.0, *)
private struct ImageAccessibility: ViewModifier {
    let alt: String?

    func body(content: Content) -> some View {
        if let alt, !alt.isEmpty {
            content
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(Text(alt))
                .accessibilityAddTraits(.isImage)
        } else {
            content.accessibilityHidden(true)
        }
    }
}

@available(iOS 17.0, macOS 14.0, *)
extension RemoteImage {
    /// Fills a full-width box of the given height without letting the image's size affect layout.
    func filling(height: CGFloat, cornerRadius: CGFloat) -> some View {
        Color.clear
            .frame(maxWidth: .infinity)
            .frame(height: height)
            .overlay { self }
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
    }

    /// Fills a full-width box with the given aspect ratio.
    func filling(aspectRatio: CGFloat, cornerRadius: CGFloat) -> some View {
        Color.clear
            .frame(maxWidth: .infinity)
            .aspectRatio(aspectRatio, contentMode: .fit)
            .overlay { self }
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
    }
}

@available(iOS 17.0, macOS 14.0, *)
struct OpenUIMediaURLKey: EnvironmentKey {
    static let defaultValue: @Sendable (URL) -> URL? = { $0 }
}

@available(iOS 17.0, macOS 14.0, *)
extension EnvironmentValues {
    // The URL an image loads from, given the one the model wrote, or `nil` to not load it.
    var openUIMediaURL: @Sendable (URL) -> URL? {
        get { self[OpenUIMediaURLKey.self] }
        set { self[OpenUIMediaURLKey.self] = newValue }
    }
}
