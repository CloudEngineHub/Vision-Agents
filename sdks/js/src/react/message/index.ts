// What the React views share for a message: its parts, its text typed out, its attachments and links.
export {
  attachmentDetails,
  attachmentDisplayName,
  type FileTypeIcon,
  fileTypeIcon,
  formatFileSize,
  isImageAttachment,
} from "./attachments.js";
export { type CopiedFlag, useCopiedFlag } from "./copied.js";
export { type AttachmentUrlAllowance, hostOf, safeAttachmentUrl, safeLinkUrl } from "./links.js";
export {
  type ShownPart,
  shownParts,
  type ToolCallActions,
  toolCallActions,
  type ToolPartView,
  toolPartView,
  visibleToolParts,
} from "./parts.js";
export { type StreamingMessage, useStreamingMessage, type UseStreamingMessageProps } from "./streaming.js";
