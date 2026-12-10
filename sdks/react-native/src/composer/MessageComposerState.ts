import {
  MessageComposerState as CoreMessageComposerState,
  type MessageComposerStateValue as CoreMessageComposerStateValue,
} from "@stream-io/stream-agents/react";

/** A photo, or another file, the person picked for their next question. */
export type ComposerAttachment = {
  readonly id: string;
  /** Where it is on the device, such as a `file://` URL, or a web URL. */
  readonly uri: string;
  /** Its name, such as the file's. */
  readonly name?: string | undefined;
  /** Its media type, such as `image/jpeg`. A photo from the pickers may have none. */
  readonly mimeType?: string | undefined;
  readonly width?: number | undefined;
  readonly height?: number | undefined;
  /** Its size, in bytes. */
  readonly size?: number | undefined;
  /** Its bytes, in base64, which the pickers read with it so it can be sent inline. */
  readonly base64?: string | undefined;
};

/** What the person is writing: `MessageComposerState.getSnapshot()`. */
export type MessageComposerStateValue = CoreMessageComposerStateValue<ComposerAttachment>;

/**
 * What the person is writing in a `MessageComposer`: its text, the photos they picked, the way to
 * ask they chose, and the question they are editing. A composer makes its own unless handed one,
 * such as to fill it from outside or keep a draft across screens.
 */
export class MessageComposerState extends CoreMessageComposerState<ComposerAttachment> {}
