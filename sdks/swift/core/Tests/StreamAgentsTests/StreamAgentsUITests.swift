import Foundation
import ImageIO
import StreamAgentsCore
@testable import StreamAgentsUI
import StreamAgentsVoice
import StreamCoreUI
import SwiftUI
import Testing

/// Unit tests for StreamAgentsUI formatting, view factory ergonomics, footer deduplication, and
/// StreamAgentsVoice presets.
@MainActor
@Suite struct StreamAgentsUITests {
    @Test func toolCallDurationFormatsMillisecondsSecondsAndMinutes() {
        #expect(formatToolCallDuration(0.042, isRunning: false) == "42ms")
        #expect(formatToolCallDuration(0.042, isRunning: true) == "0.0s")
        #expect(formatToolCallDuration(0.4, isRunning: true) == "0.4s")
        #expect(formatToolCallDuration(2.7, isRunning: false) == "2.7s")
        #expect(formatToolCallDuration(64, isRunning: false) == "1m 04s")
        #expect(formatToolCallDuration(125.8, isRunning: true) == "2m 05s")
    }

    /// A reply's calls show until it has words, then only those running, waiting on the person, or
    /// a sign-in they can retry, and on a reply's own rows those that failed.
    @Test func aReplysToolCallsGoOnceItHasWordsButThoseStillUnderWay() {
        let done = ToolCall(id: "tc-1", name: "web_search", status: .completed)
        let running = ToolCall(id: "tc-2", name: "calendar_lookup", status: .running)
        let asking = ToolCall(id: "tc-3", name: "send_email", status: .awaitingApproval)
        let retry = ToolCall(
            id: "tc-4",
            name: "github_auth",
            status: .failed,
            authorization: ToolAuthorization(id: "tc-4", title: "Connect GitHub", canRetry: true)
        )
        let failed = ToolCall(id: "tc-5", name: "web_search", status: .failed)
        let calls = [done, running, asking, retry, failed]

        #expect(ToolCall.shown(calls, saying: "").map(\.id) == ["tc-1", "tc-2", "tc-3", "tc-4", "tc-5"])
        #expect(ToolCall.shown(calls, saying: " \n").count == 5, "no words yet")
        #expect(ToolCall.shown(calls, saying: "Sunny").map(\.id) == ["tc-2", "tc-3", "tc-4"])
        #expect(
            ToolCall.shown(calls, saying: "Sunny", keepingFailures: true).map(\.id) == ["tc-2", "tc-3", "tc-4", "tc-5"],
            "a reply keeps what failed in its history")
    }

    /// A call's row says it waits for the person, rather than a time counting up as if the agent
    /// still worked, with the seconds left only when the limit is known, and a failure in plain
    /// words, whatever error the agent was given. A sign-in that can be tried again says why.
    @Test func aToolCallsRowSaysItWaitsForThePersonAndAFailureInPlainWords() {
        let start = Date(timeIntervalSince1970: 10)
        var waiting = ToolCall(
            id: "tc-1", name: "get_location", status: .awaitingApproval, detail: "Checking where you are", startedAt: start)
        #expect(waiting.statusLine(at: start.addingTimeInterval(4)) == "Waiting for you")
        waiting.timeout = 30
        #expect(waiting.statusLine(at: start.addingTimeInterval(5)) == "Waiting for you · 25s left")
        #expect(waiting.statusLine(at: start.addingTimeInterval(31)) == "Waiting for you")

        for error in [
            "the tool failed", "session: get_location did not answer within 30s: context deadline exceeded",
            "Location access was denied",
        ] {
            let failed = ToolCall(id: "tc-2", name: "get_location", status: .failed, detail: error, duration: 19.3)
            #expect(failed.statusLine(at: start) == "Didn't complete", "not \"\(error)\"")
        }
        #expect(ToolCall(id: "tc-3", name: "get_location", status: .failed).statusLine(at: start) == "Didn't complete")

        let signIn = ToolCall(
            id: "tc-4", name: "github_auth", status: .failed, detail: "The sign-in expired",
            authorization: ToolAuthorization(id: "tc-4", title: "Connect GitHub", canRetry: true))
        #expect(signIn.statusLine(at: start) == "The sign-in expired")
        let declined = ToolCall(id: "tc-5", name: "send_email", status: .cancelled, detail: "Not confirmed in time")
        #expect(declined.statusLine(at: start) == "Not confirmed in time")
    }

    @Test func voiceVisualHasExtensibleClassPresets() {
        #expect(VoiceVisual.allCases == [.glow, .wave])
        #expect(VoiceVisual.glow != VoiceVisual.wave)
        #expect(VoiceVisual(rawValue: "glow") == .glow)
        #expect(VoiceVisual(rawValue: "custom") != .glow)
    }

    @Test func footerSkipsToolCallsAlreadyRenderedOnLatestReply() {
        let renderedCall = ToolCall(id: "tc-1", name: "web_search", status: .running)
        let pendingCall = ToolCall(id: "tc-2", name: "calendar_lookup", status: .running)
        let retryCall = ToolCall(
            id: "tc-3",
            name: "github_auth",
            status: .failed,
            authorization: ToolAuthorization(id: "tc-3", title: "Connect GitHub", canRetry: true)
        )
        let latestReply = AIMessage(
            id: "m-2",
            role: .assistant,
            text: "",
            isGenerating: true,
            parts: [.tool(renderedCall)]
        )

        let shownAll = DefaultSessionFooter.unrenderedActiveToolCalls(
            activeToolCalls: [renderedCall, pendingCall, retryCall],
            messages: [latestReply],
            showToolCalls: true
        )
        #expect(shownAll.map(\.id) == ["tc-2", "tc-3"])

        let shownRetryOnly = DefaultSessionFooter.unrenderedActiveToolCalls(
            activeToolCalls: [renderedCall, pendingCall, retryCall],
            messages: [latestReply],
            showToolCalls: false
        )
        #expect(shownRetryOnly.map(\.id) == ["tc-3"])
    }

    @Test func defaultAndCustomFactoriesSatisfyViewSignaturesWithoutExplicitGenerics() {
        // Verifies compile-time generic type inference for all public views with both default and custom factories.
        func checkViews(
            sessionState: AgentSessionState,
            voiceState: VoiceState,
            message: AIMessage
        ) {
            let _: AgentSessionView<DefaultAgentSessionComponentFactory<NoAIUIRenderers>> =
                AgentSessionView(state: sessionState)
            let _: AgentSessionView<CustomSessionFactory> =
                AgentSessionView(state: sessionState, componentFactory: CustomSessionFactory())

            let _: MessageList<DefaultAgentSessionComponentFactory<NoAIUIRenderers>, NoAIUIRenderers> =
                MessageList(state: sessionState)
            let _: MessageList<CustomSessionFactory, NoAIUIRenderers> =
                MessageList(state: sessionState, componentFactory: CustomSessionFactory())

            let _: UserMessageItem<DefaultAgentSessionComponentFactory<NoAIUIRenderers>> =
                UserMessageItem(text: "Hello")
            let _: AssistantMessageItem<DefaultAgentSessionComponentFactory<NoAIUIRenderers>> =
                AssistantMessageItem(options: AssistantMessageOptions(message: message))

            let _: MessageComposer<DefaultMessageComposerFactory> =
                MessageComposer(state: sessionState)
            let _: MessageComposer<DefaultMessageComposerFactory> =
                MessageComposer(state: sessionState, placeholder: "Ask...", enableAttachments: false)
            let _: MessageComposer<CustomMessageComposerFactory> =
                MessageComposer(state: sessionState, viewFactory: CustomMessageComposerFactory())

            let _: SuggestionsView = SuggestionsView(suggestions: ["One", "Two"]) { _ in }

            let _: VoiceView<DefaultVoiceViewFactory> = VoiceView(state: voiceState)
            let _: VoiceView<CustomVoiceFactory> = VoiceView(state: voiceState, viewFactory: CustomVoiceFactory())
        }

        _ = checkViews
        #expect(DefaultAgentSessionComponentFactory.shared === DefaultAgentSessionComponentFactory.shared)
        #expect(DefaultMessageComposerFactory.shared === DefaultMessageComposerFactory.shared)
        #expect(DefaultVoiceViewFactory.shared === DefaultVoiceViewFactory.shared)
    }

    @Test func appearanceColorsDeriveLazilyFromDesignSystemTokens() {
        let tokens = DesignSystemTokens()
        tokens.colors.accentWarning = .systemPurple
        tokens.colors.accentError = .systemPink
        tokens.colors.accentPrimary = .systemTeal

        let appearance = AIAppearance(tokens: tokens)
        #expect(appearance.tokens.colors.accentWarning == .systemPurple)
        #expect(appearance.tokens.colors.buttonPrimaryBackground == .systemTeal)
        #expect(appearance.tokens.colors.buttonDestructiveBackground == .systemPink)
        #expect(appearance.colors.toolCallFailure == .systemPink)
        #expect(appearance.colors.toolCallAccent == .systemTeal)
        #expect(appearance.colors.voiceVisualization == [.systemTeal])
        #expect(appearance.colors.voiceListeningVisualization == [.systemPink, .systemPurple])
        #expect(!VoiceIndicator.defaultListeningColors.isEmpty)
    }

    @Test func sharedRemoteImageLoaderValidatesSchemesAndCachesFailures() async {
        #expect(RemoteImageLoader.url(from: "https://example.com/a.png") != nil)
        #expect(RemoteImageLoader.url(from: "http://example.com/a.png") != nil)
        #expect(RemoteImageLoader.url(from: "file:///etc/passwd") == nil)
        #expect(RemoteImageLoader.url(from: "javascript:alert(1)") == nil)

        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            var value = 0
            func increment() {
                lock.lock()
                value += 1
                lock.unlock()
            }
        }
        let fetches = Counter()
        let loader = RemoteImageLoader(
            maxBytes: 4,
            failureLifetime: 60,
            fetch: { _, _ in
                fetches.increment()
                return Data([1, 2, 3, 4, 5])
            }
        )
        let url = URL(string: "https://example.com/oversized.png")!
        let first = await loader.image(for: url)
        #expect(first == nil)
        #expect(loader.hasFailed(url))
        let second = await loader.image(for: url)
        #expect(second == nil)
        #expect(fetches.value == 1)
    }

    /// A Markdown image whose view goes away before it loads, such as a row scrolled past or a
    /// screen pushed over it, loads when the view comes back: `.task(id:)` runs again with the
    /// same image, which must not find it failed.
    @Test func aMarkdownImageWhoseViewLeftMidLoadLoadsWhenItComesBack() async throws {
        final class Fetches: @unchecked Sendable {
            private let lock = NSLock()
            private var count = 0
            func next() -> Int {
                lock.lock()
                defer { lock.unlock() }
                count += 1
                return count
            }
            var value: Int {
                lock.lock()
                defer { lock.unlock() }
                return count
            }
        }
        let png = try pngData()
        let fetches = Fetches()
        let loader = RemoteImageLoader(fetch: { _, _ in
            // The first download lasts until the view leaves.
            if fetches.next() == 1 {
                try await Task.sleep(nanoseconds: 60_000_000_000)
            }
            return png
        })
        let model = NetworkImageModel()
        model.imageLoaderChanged(loader)
        let source = ImageSource(url: URL(string: "https://images.example.com/a.png")!, scale: 1)

        let shown = Task { await model.sourceChanged(source) }
        #expect(await until { fetches.value == 1 })
        shown.cancel()
        await shown.value
        await model.sourceChanged(source)

        #expect(model.image.image != nil)
        #expect(fetches.value == 2)
    }

    @Test func markdownFilteringLinksStripsDisallowedSchemes() {
        let content = MarkdownContent("Visit [Stream](https://getstream.io) or [Call](tel:12345)")
        let filtered = content.filteringLinks { $0.scheme == "https" }
        guard case let .paragraph(inlines)? = filtered.blocks.first else {
            Issue.record("Expected paragraph block")
            return
        }
        let links = inlines.compactMap { inline -> String? in
            if case let .link(destination, _) = inline { return destination }
            return nil
        }
        #expect(links == ["https://getstream.io"])
        #expect(inlines.renderPlainText().contains("Call"))
    }
  
    /// Sending ends editing, so the keyboard goes down and the reply has the screen.
    @Test func sendingEndsEditing() {
        let composer = MessageComposerState(isTextFieldFocused: true)
        composer.text = "Can you check the spacing too?"

        composer.clearAfterSending()

        #expect(!composer.isTextFieldFocused)
    }
}

@MainActor
private final class CustomSessionFactory: AgentSessionComponentFactory {
    func makeTopBar(options: TopBarOptions) -> some View {
        Text(options.hasMessages ? "Active" : "New")
    }

    func makeEmptyView(options: EmptyViewOptions) -> some View {
        Text("Empty")
    }
}

@MainActor
private final class CustomMessageComposerFactory: MessageComposerFactory {
    func makeTrailingComposerView(options: MessageComposerTrailingViewOptions) -> some View {
        Image(systemName: "waveform")
    }
}

@MainActor
private final class CustomVoiceFactory: VoiceViewFactory {
    func makeTopBar(options: VoiceTopBarOptions) -> some View {
        Text("Voice Header")
    }
}

// A 4×4 PNG, for a download to hand over.
private func pngData() throws -> Data {
    let context = try #require(
        CGContext(
            data: nil, width: 4, height: 4, bitsPerComponent: 8, bytesPerRow: 0,
            space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        )
    )
    let image = try #require(context.makeImage())
    let data = NSMutableData()
    let destination = try #require(CGImageDestinationCreateWithData(data, "public.png" as CFString, 1, nil))
    CGImageDestinationAddImage(destination, image, nil)
    try #require(CGImageDestinationFinalize(destination))
    return data as Data
}
