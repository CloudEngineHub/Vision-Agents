The voice screen's caption has no outline, only its soft fill: an outline made it look like a button. A caption is no longer cut at two lines with an ellipsis, which hid the newest words while the agent was still saying them. It grows to about four lines; a longer one scrolls inside the same fixed band, kept on its newest words as they come, with the earlier lines fading out at the top edge. The band keeps its height, so the indicator above it never moves. A short caption still hugs its text.

Swift does this in `VoiceCaptions` (StreamAgentsVoice).

Other SDKs need to update their caption view the same way: Kotlin, Dart, React and React Native.
