//
// Copyright © 2026 Stream.io Inc. All rights reserved.
//

import Foundation

@available(iOS 15.0, macOS 12.0, *)
enum L10n {
    enum Composer {
        static var placeholderAskAnything: String {
            localized("composer.placeholder.ask_anything", comment: "Placeholder shown in the message composer text field.")
        }
        
        static var buttonAllPhotos: String {
            localized("composer.button.all_photos", comment: "Label for the button that shows the full photo library.")
        }

        static var photosFailedTitle: String {
            localized("composer.photos_failed.title", comment: "Title of the alert shown when photos picked from the library couldn't be loaded.")
        }

        static var photosFailedMessage: String {
            localized("composer.photos_failed.message", comment: "Message of the alert shown when photos picked from the library couldn't be loaded.")
        }

        static var addAttachments: String {
            localized("composer.button.add_attachments", comment: "Accessibility label of the button that opens the attachment picker.")
        }

        static var send: String {
            localized("composer.button.send", comment: "Accessibility label of the button that sends the message.")
        }

        static var stopGenerating: String {
            localized("composer.button.stop_generating", comment: "Accessibility label of the button that stops the response being generated.")
        }

        static var startDictation: String {
            localized("composer.button.start_dictation", comment: "Accessibility label of the button that starts dictating into the composer.")
        }

        static var stopDictation: String {
            localized("composer.button.stop_dictation", comment: "Accessibility label of the button that stops dictating into the composer.")
        }
    }
    
    enum StreamingMessage {
        static var codeBlockLanguageFallback: String {
            localized("streaming.code_block.language_fallback", comment: "Fallback name for code blocks when no language is provided.")
        }

        static func imageLink(_ description: String) -> String {
            String(
                format: localized("streaming.image_link", comment: "A link to an image in a reply, shown instead of the image. The argument is the image's description, or the name of the site that has it."),
                description
            )
        }
    }
    
    enum Conversation {
        static var scrollToLatest: String {
            localized("conversation.button.scroll_to_latest", comment: "Accessibility label of the button that scrolls to the end of the conversation.")
        }
    }

    enum Sidebar {
        static var close: String {
            localized("sidebar.button.close", comment: "Accessibility label of the dimmed content next to the open sidebar, which closes it.")
        }
    }

    enum Attachment {
        static var image: String {
            localized("attachment.image", comment: "The name of an image attachment without one of its own.")
        }

        static var file: String {
            localized("attachment.file", comment: "The name of a file attachment without one of its own.")
        }

        static func details(_ type: String, _ size: String) -> String {
            String(
                format: localized("attachment.details", comment: "A file's type and size. The arguments are its type, such as PDF, and its size, such as 2.4 MB."),
                type,
                size
            )
        }
    }

    enum MessageActions {
        static var copy: String {
            localized("message_actions.copy", comment: "Copies a message's text.")
        }

        static var copied: String {
            localized("message_actions.copied", comment: "Said for a moment once a message's text is copied.")
        }

        static var share: String {
            localized("message_actions.share", comment: "Shares a reply's text.")
        }

        static var regenerate: String {
            localized("message_actions.regenerate", comment: "Asks the AI agent for a new reply in place of this one.")
        }

        static var ratePositive: String {
            localized("message_actions.rate_positive", comment: "Rates a reply as good.")
        }

        static var rateNegative: String {
            localized("message_actions.rate_negative", comment: "Rates a reply as bad.")
        }
    }

    enum Reasoning {
        static var thinking: String {
            localized("reasoning.title.thinking", comment: "Header of a model's reasoning while the model is still thinking.")
        }
        
        static func thinkingFor(_ duration: String) -> String {
            String(
                format: localized("reasoning.title.thinking_for", comment: "Header of a model's reasoning while it thinks. The argument is how long so far, such as 7s."),
                duration
            )
        }
        
        static var thought: String {
            localized("reasoning.title.thought", comment: "Header of a model's finished reasoning when its duration is unknown.")
        }
        
        static func thoughtFor(_ duration: String) -> String {
            String(
                format: localized("reasoning.title.thought_for", comment: "Header of a model's finished reasoning. The argument is a duration such as 12s."),
                duration
            )
        }
        
        static var showHint: String {
            localized("reasoning.accessibility.show", comment: "Accessibility hint of the reasoning header while the reasoning is hidden.")
        }
        
        static var hideHint: String {
            localized("reasoning.accessibility.hide", comment: "Accessibility hint of the reasoning header while the reasoning is shown.")
        }
    }
    
    enum ToolCall {
        static var awaitingAuthorization: String {
            localized("tool_call.status.awaiting_authorization", comment: "A tool call waiting for a person to sign in at a provider it needs.")
        }
        
        static var waitingForYou: String {
            localized("tool_call.status.waiting_for_you", comment: "A tool call waiting for the person to allow or decline it.")
        }
        
        static func secondsLeft(_ waiting: String, _ seconds: Int) -> String {
            String(
                format: localized("tool_call.status.seconds_left", comment: "A tool call waiting for the person, and how long it waits. The arguments are what it waits for, such as Waiting for you, and the whole seconds left, such as 25."),
                waiting,
                seconds
            )
        }
        
        static var failed: String {
            localized("tool_call.status.failed", comment: "A tool call that failed.")
        }
        
        static var cancelled: String {
            localized("tool_call.status.cancelled", comment: "A tool call that was cancelled.")
        }
        
        static var tryAgain: String {
            localized("tool_call.button.try_again", comment: "Button on a failed tool call, or a sign-in that did not go through, that tries again.")
        }
        
        static var unsupported: String {
            localized("ai_part.unsupported", comment: "Placeholder for an AI step this version of the app can't show.")
        }
    }
    
    enum ToolApproval {
        static var notSent: String {
            localized("tool_approval.error.not_sent", comment: "Shown under a tool call's question when the person's answer could not be sent.")
        }
    }
    
    enum ToolAuthorization {
        static var connect: String {
            localized("tool_authorization.button.connect", comment: "Button that opens the sign-in at a provider a tool call of the AI agent needs.")
        }
        
        static var connecting: String {
            localized("tool_authorization.button.connecting", comment: "The connect button while the sign-in is open or finishing.")
        }
        
        static var decline: String {
            localized("tool_authorization.button.decline", comment: "Button that declines to sign in, so the tool call never runs.")
        }
    }
    
    enum Charts {
        static var series: String {
            localized("charts.series", comment: "Name of a chart's data series when the chart gives it none.")
        }
        
        static var pie: String {
            localized("charts.pie", comment: "Name of a pie chart's data when the chart gives it none.")
        }
        
        static var axisX: String {
            localized("charts.axis.x", comment: "Label of a chart's horizontal axis when the chart gives it none.")
        }
        
        static var axisY: String {
            localized("charts.axis.y", comment: "Label of a chart's vertical axis when the chart gives it none.")
        }
        
        static var size: String {
            localized("charts.size", comment: "Label of the size of a bubble chart's points.")
        }
        
        static var value: String {
            localized("charts.value", comment: "Label of the values of a pie chart or heatmap.")
        }
        
        static var category: String {
            localized("charts.category", comment: "Label of the categories of a pie chart.")
        }
        
        static var bin: String {
            localized("charts.bin", comment: "Label of a histogram's ranges of values.")
        }
        
        static var count: String {
            localized("charts.count", comment: "Label of how many values fall in each of a histogram's ranges.")
        }
    }
    
    enum Transcription {
        static var recognizerUnavailable: String {
            localized("transcription.error.recognizer_unavailable", comment: "Error shown when the speech recognizer cannot be used.")
        }

        static var speechRecognitionDenied: String {
            localized("transcription.error.speech_recognition_denied", comment: "Error shown when the person hasn't allowed speech recognition.")
        }

        static var microphoneDenied: String {
            localized("transcription.error.microphone_denied", comment: "Error shown when the person hasn't allowed the microphone.")
        }
    }

    private static func localized(_ key: String, comment: StaticString) -> String {
        AIAppearance.localizationProvider(key, "Localizable")
    }
}
