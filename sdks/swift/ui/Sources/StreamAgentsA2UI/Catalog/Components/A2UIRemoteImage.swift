//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import Foundation
import StreamAgentsUI
import SwiftUI

// An image the agent linked to, loaded through the shared loader.
@available(iOS 15.0, macOS 12.0, *)
struct A2UIRemoteImage<Content: View, Placeholder: View>: View {
    let url: URL
    @ViewBuilder let content: (Image) -> Content
    // Shown while the image loads, and given `true` when it can't.
    @ViewBuilder let placeholder: (_ failed: Bool) -> Placeholder

    @State private var loaded: CGImage?
    @State private var loadedURL: URL?
    @State private var failed = false

    var body: some View {
        Group {
            if let image = loadedURL == url ? loaded : RemoteImageLoader.shared.cachedImage(for: url) {
                content(Image(decorative: image, scale: 1))
            } else {
                placeholder(failed && loadedURL == url)
            }
        }
        .task(id: url) {
            guard loadedURL != url || loaded == nil else { return }
            let image = await RemoteImageLoader.shared.image(for: url)
            guard !Task.isCancelled else { return }
            loaded = image
            loadedURL = url
            failed = image == nil
        }
    }
}
