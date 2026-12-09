The composer's text field grows with its text up to about five lines, with or without attachments, then scrolls inside. Before, the screen split its height evenly between the message list and the composer, so with a photo above the field the field dropped to one line and a longer question scrolled out of view. Now the composer is sized first and the list takes what is left; the photos row keeps its height, and only the field gives lines back on a short screen (a large text size with the keyboard up). Sending now ends editing, so the keyboard goes down and the reply has the screen; an app can still focus the field again.

Swift does this in StreamAgentsUI: `MessageComposerContentView` (the composer's `layoutPriority`), `MessageComposerInputView` (the photos row holds its own height) and `MessageComposerState.clearAfterSending()` (sets `isTextFieldFocused` to false).

Other SDKs need to update their composer the same way: Kotlin, Dart, React and React Native.
