//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import StreamCore
import SwiftUI

/// The default central input area rendered by ``MessageComposer``.
///
/// Contains a multi-line `TextField` (a single line before iOS 16), an inline
/// ``SpeechToTextButton``, a send button, and a stop-generating button. It also shows
/// attachment thumbnails and the active chat-option chip when those are present on the composer
/// state.
///
/// `MessageComposerInputView` observes ``MessageComposerState/isTextFieldFocused`` and keeps
/// the keyboard in sync: set `isTextFieldFocused = true` to programmatically focus
/// the field and `false` to dismiss the keyboard. Sending sets it to `false`
/// (``MessageComposerState/clearAfterSending()``), so the keyboard goes down.
///
/// Override ``MessageComposerFactory/makeComposerInputView(options:)`` to replace this
/// view with your own implementation while keeping the rest of the composer intact.
@available(iOS 15.0, macOS 12.0, *)
public struct MessageComposerInputView<TrailingView: View>: View {
    @ObservedObject var composerState: MessageComposerState
    @ObservedObject var speechHandler: SpeechHandler

    @Injected(\.aiAppearance.colors) private var colors
    @Injected(\.aiAppearance.fonts) private var fonts
    @Injected(\.aiAppearance.images) private var images
    @Injected(\.aiAppearance.tokens.layout) private var layout

    /// Shown inside the field while it is empty and nothing is generating.
    private let trailingView: TrailingView
    private let placeholderText: String?

    var onMessageSend: (MessageData) -> Void
    var onStopGenerating: (() -> Void)?

    @FocusState var isFocused: Bool

    public init(
        composerState: MessageComposerState,
        speechHandler: SpeechHandler,
        trailingView: TrailingView,
        placeholder: String? = nil,
        onMessageSend: @escaping (MessageData) -> Void,
        onStopGenerating: (() -> Void)? = nil
    ) {
        self.composerState = composerState
        self.speechHandler = speechHandler
        self.trailingView = trailingView
        self.placeholderText = placeholder
        self.onMessageSend = onMessageSend
        self.onStopGenerating = onStopGenerating
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: layout.spacingXs) {
            Group {
                if !composerState.attachments.isEmpty {
                    // It runs past this group's padding and the field's, to the field's edges.
                    SelectedAttachmentsRow(composerState: composerState, edgeInset: layout.spacingXxs + layout.spacingXs)
                }

                if let selectedChatOption = composerState.selectedChatOption {
                    SelectedChatOptionChip(option: selectedChatOption) {
                        withAnimation {
                            composerState.selectedChatOption = nil
                        }
                    }
                }
            }
            .padding([.top, .horizontal], layout.spacingXxs)
            // The photos' scroll view would take any height it is offered, which leaves the field
            // fewer lines. Only the field gives way when the screen is short.
            .fixedSize(horizontal: false, vertical: true)

            HStack(alignment: .bottom, spacing: layout.spacingXs) {
                textField
                    .padding(.leading, layout.spacingXs)
                    .padding(.vertical, layout.spacingXxs)
                    // One line sits level with the buttons.
                    .frame(minHeight: layout.buttonVisualHeightSm)

                actions
            }
        }
        .padding(layout.spacingXs)
        .background(
            RoundedRectangle(cornerRadius: layout.radius3xl)
                .fill(Color(colors.composerBackground))
                .elevation(light: layout.lightElevation1, dark: layout.darkElevation1)
        )
        .overlay(RoundedRectangle(cornerRadius: layout.radius3xl).strokeBorder(Color(colors.composerBorder)))
        .onAppear {
            if composerState.isTextFieldFocused {
                isFocused = true
            }
        }
        .onChange(of: composerState.isTextFieldFocused) { newValue in
            isFocused = newValue
        }
        .onChange(of: isFocused) { newValue in
            // So setting it again focuses the field after the person dismissed the keyboard.
            if composerState.isTextFieldFocused != newValue {
                composerState.isTextFieldFocused = newValue
            }
        }
        .onChange(of: composerState.text) { newText in
            if newText.isEmpty {
                speechHandler.stop()
            }
        }
    }

    // Before iOS 16 a text field can't grow as its text wraps, so it stays one line.
    @ViewBuilder
    private var textField: some View {
        let label = placeholderText ?? L10n.Composer.placeholderAskAnything
        Group {
            if #available(iOS 16, *) {
                TextField(text: $composerState.text, prompt: placeholder, axis: .vertical) {
                    Text(label)
                }
                .lineLimit(1...5)
            } else {
                TextField(text: $composerState.text, prompt: placeholder) {
                    Text(label)
                }
            }
        }
        .textFieldStyle(.plain)
        .font(fonts.composerInput)
        .focused($isFocused)
    }

    private var placeholder: Text {
        Text(placeholderText ?? L10n.Composer.placeholderAskAnything)
            .foregroundColor(Color(colors.composerPlaceholder))
    }

    // The trailing view, the send button and the stop button share one spot and only fade in
    // and out, so the field never changes width as you type.
    private var actions: some View {
        ZStack {
            trailingView
                .opacity(composerState.isGenerating ? 0 : (canSend ? 0 : 1))
                .accessibilityHidden(composerState.isGenerating || canSend)

            Button {
                send()
            } label: {
                images.composerSend
                    .resizable()
                    .scaledToFit()
                    .font(fonts.composerSendButtonIcon)
                    .foregroundStyle(Color(colors.composerSendButtonIcon))
                    .frame(width: layout.iconSizeMd, height: layout.iconSizeMd)
                    .padding(layout.buttonPaddingYSm)
                    .background(Circle().fill(Color(colors.composerSendButtonBackground)))
                    .contentShape(Circle())
            }
            .opacity(composerState.isGenerating ? 0 : (canSend ? 1 : 0))
            .accessibilityLabel(L10n.Composer.send)
            .accessibilityHidden(composerState.isGenerating || !canSend)

            Button {
                onStopGenerating?()
            } label: {
                images.composerStopGenerating
                    .font(fonts.composerIcon)
                    .foregroundStyle(Color(colors.composerIcon))
                    .frame(width: layout.iconSizeMd, height: layout.iconSizeMd)
                    .padding(layout.buttonPaddingYSm)
                    .contentShape(Circle())
            }
            .opacity(composerState.isGenerating ? 1 : 0)
            .accessibilityLabel(L10n.Composer.stopGenerating)
            .accessibilityHidden(!composerState.isGenerating)
        }
    }

    private func send() {
        guard canSend else { return }
        // Stopped first, also while it is starting, so what it hears doesn't come back into the
        // empty composer.
        speechHandler.stop()
        onMessageSend(.init(text: text, attachments: composerState.attachments, chatOption: composerState.selectedChatOption))
        composerState.clearAfterSending()
    }

    var text: String {
        composerState.text
    }

    // Something to send: text, or files without text.
    private var canSend: Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !composerState.attachments.isEmpty
    }
}

@available(iOS 15.0, macOS 12.0, *)
public extension MessageComposerInputView where TrailingView == SpeechToTextButton {
    /// Creates the input with the default ``SpeechToTextButton`` inside the field.
    init(
        composerState: MessageComposerState,
        speechHandler: SpeechHandler,
        onMessageSend: @escaping (MessageData) -> Void,
        onStopGenerating: (() -> Void)? = nil
    ) {
        self.init(
            composerState: composerState,
            speechHandler: speechHandler,
            trailingView: SpeechToTextButton(speechHandler: speechHandler) { newText in
                composerState.text = newText
            },
            onMessageSend: onMessageSend,
            onStopGenerating: onStopGenerating
        )
    }
}
