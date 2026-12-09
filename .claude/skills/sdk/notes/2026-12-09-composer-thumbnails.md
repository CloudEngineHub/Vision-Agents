The composer's row of photos picked for the next message runs out to the field's edges, its first and last photos still level with the text, instead of being cut hard inside them. It fades softly at an edge while a photo is hidden past it, as an alpha mask so it works on any background and in dark mode. Nothing fades when every photo shows whole: only the room at the ends scrolling out of view doesn't count. Scrolled to the end, the fade at that end goes and one shows at the start. The fades are on the screen's left and right as measured, so they stay on the right ends right to left. The photos keep their size.

Swift does this in `SelectedAttachmentsRow` (StreamAgentsUI), whose `Overflow` decides which ends fade.

Other SDKs need to update their composer's picked-attachments row the same way: Kotlin, Dart, React and React Native.
