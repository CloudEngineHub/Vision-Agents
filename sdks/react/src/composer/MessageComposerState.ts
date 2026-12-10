import {
  MessageComposerState as CoreMessageComposerState,
  type MessageComposerStateValue as CoreMessageComposerStateValue,
} from "@stream-io/stream-agents/react";

/** A file the person picked for their next question. */
export type ComposerAttachment = {
  readonly id: string;
  readonly file: File;
};

/** What the person is writing: `MessageComposerState.getSnapshot()`. */
export type MessageComposerStateValue = CoreMessageComposerStateValue<ComposerAttachment>;

/**
 * What the person is writing in a `MessageComposer`: its text, the files they picked and the way
 * to ask they chose. A composer makes its own unless handed one, such as to fill it from outside
 * or keep a draft across screens.
 */
export class MessageComposerState extends CoreMessageComposerState<ComposerAttachment> {
  /** Adds the files the person picked. */
  addFiles(files: Iterable<File>): void {
    this.addAttachments([...files].map((file) => ({ file })));
  }
}
