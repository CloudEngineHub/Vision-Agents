The "Thinking… 2s" row shown before any reasoning arrives looked like a control: a rule on its left and a disclosure chevron, yet tapping it did nothing, since there was nothing to open. A reasoning header now has the rule and the chevron only while it has reasoning text to show, and only then can it be tapped or does accessibility call it a button with a show or hide hint. With no text it is a status: icon, title and timer, in the same place, so nothing moves when the first thoughts arrive and the rule and chevron appear. The timer keeps counting through that change. A step with text still opens and folds on a tap, as before.

Swift does this in `StreamingReasoningView` (StreamAgentsUI), which `AIThinkingView` and each reasoning part use.

Other SDKs need to update their thinking row and reasoning header the same way: Kotlin, Dart, React and React Native.
