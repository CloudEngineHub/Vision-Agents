//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

#if canImport(AVFoundation)
import AVFoundation
#endif
import StreamAgentsCore
import StreamCore
import SwiftUI

/// Drop-in full-screen voice call UI backed by a ``VoiceState``.
///
/// Handles iOS microphone permission requests cleanly before starting a call, displays the live
/// ``VoiceIndicator``, fixed-height ``VoiceCaptions``, inline errors, the tools the agent calls
/// (``VoiceToolCalls``), tool approval cards (``VoiceToolApprovalCard``), and ``VoiceControls``.
/// Customize any slot by conforming to ``VoiceViewFactory``.
@available(iOS 15.0, macOS 12.0, *)
public struct VoiceView<Factory: VoiceViewFactory>: View {
    @ObservedObject public var state: VoiceState
    public let visual: VoiceVisual
    public let autoStart: Bool
    public let containerColor: Color?
    public let indicatorColors: [Color]?
    public let listeningColors: [Color]?
    public let viewFactory: Factory

    @State private var permissionError: String?
    @State private var didAutoStart = false

    @Injected(\.aiAppearance.tokens.colors) private var tokenColors
    @Injected(\.aiAppearance.tokens.fonts) private var tokenFonts
    @Injected(\.aiAppearance.tokens.layout) private var layout

    public init(
        state: VoiceState,
        visual: VoiceVisual = .glow,
        autoStart: Bool = false,
        containerColor: Color? = nil,
        indicatorColors: [Color]? = nil,
        listeningColors: [Color]? = nil,
        viewFactory: Factory = DefaultVoiceViewFactory.shared
    ) {
        self.state = state
        self.visual = visual
        self.autoStart = autoStart
        self.containerColor = containerColor
        self.indicatorColors = indicatorColors
        self.listeningColors = listeningColors
        self.viewFactory = viewFactory
    }

    public var body: some View {
        let bg = containerColor ?? Color(tokenColors.backgroundCoreApp)
        let displayedError = permissionError ?? state.error

        VStack(spacing: 0) {
            viewFactory.makeTopBar(options: .init())

            Spacer(minLength: layout.spacingMd)

            viewFactory.makeIndicator(
                options: .init(
                    phase: state.phase,
                    audioLevel: state.audioLevel,
                    visual: visual,
                    colors: indicatorColors,
                    listeningColors: listeningColors
                )
            )

            Spacer(minLength: layout.spacingSm)

            if let displayedError, !displayedError.isEmpty {
                Text(displayedError)
                    .font(tokenFonts.footnote)
                    .foregroundStyle(Color(tokenColors.accentError))
                    .multilineTextAlignment(.center)
                    .padding(.horizontal, layout.spacingXl)
                    .padding(.bottom, layout.spacingXs)
            }

            if !state.toolCalls.isEmpty {
                viewFactory.makeToolCalls(options: .init(toolCalls: state.toolCalls))
                    .padding(.horizontal, layout.spacingLg)
                    .padding(.bottom, layout.spacingSm)
            }

            if let approval = state.pendingApproval {
                viewFactory.makeToolApproval(
                    options: .init(approval: approval) { allowed in
                        state.decideTool(approval.id, allowed: allowed)
                    }
                )
                .padding(.horizontal, layout.spacingLg)
                .padding(.bottom, layout.spacingSm)
            }

            viewFactory.makeCaptions(options: .init(caption: state.caption))
                .padding(.bottom, layout.spacingSm)

            viewFactory.makeControls(options: .init(state: state, onStart: requestPermissionAndStart))
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(bg.ignoresSafeArea())
        .task {
            if autoStart, !didAutoStart, !state.isActive {
                didAutoStart = true
                requestPermissionAndStart()
            }
        }
    }

    @MainActor
    private func requestPermissionAndStart() {
        permissionError = nil
        #if os(iOS)
        let session = AVAudioSession.sharedInstance()
        switch session.recordPermission {
        case .granted:
            state.start()
        case .denied:
            permissionError = "Microphone permission is required to talk to the agent. Enable it in Settings."
        case .undetermined:
            Task { @MainActor in
                let granted = await withCheckedContinuation { continuation in
                    session.requestRecordPermission { allowed in
                        continuation.resume(returning: allowed)
                    }
                }
                if granted {
                    permissionError = nil
                    state.start()
                } else {
                    permissionError = "Microphone permission is required to talk to the agent."
                }
            }
        @unknown default:
            state.start()
        }
        #else
        state.start()
        #endif
    }
}
