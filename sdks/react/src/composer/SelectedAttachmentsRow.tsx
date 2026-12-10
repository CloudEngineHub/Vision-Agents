import { useEffect, useRef, useState } from "react";
import { useIsomorphicLayoutEffect } from "@stream-io/stream-agents/react";

import { IconFile, IconXmark } from "../icons.js";
import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";
import type { ComposerAttachment } from "./MessageComposerState.js";

const fileSize = new Intl.NumberFormat("en", { notation: "compact", style: "unit", unit: "byte", unitDisplay: "narrow" });

// An object URL per picked picture, made once and revoked once it is removed or the row goes.
const usePreviewUrls = (attachments: readonly ComposerAttachment[]) => {
  const urls = useRef(new Map<string, string>());
  const [sources, setSources] = useState<Readonly<Record<string, string>>>({});
  useIsomorphicLayoutEffect(() => {
    if (typeof URL.createObjectURL !== "function") {
      return;
    }
    const made = urls.current;
    const pictures = new Set<string>();
    for (const { file, id } of attachments) {
      if (file.type.startsWith("image/")) {
        pictures.add(id);
        if (!made.has(id)) {
          made.set(id, URL.createObjectURL(file));
        }
      }
    }
    for (const [id, url] of made) {
      if (!pictures.has(id)) {
        URL.revokeObjectURL(url);
        made.delete(id);
      }
    }
    setSources(Object.fromEntries(made));
  }, [attachments]);
  useEffect(() => {
    const made = urls.current;
    return () => {
      made.forEach((url) => URL.revokeObjectURL(url));
      made.clear();
    };
  }, []);
  return sources;
};

export type SelectedAttachmentsRowProps = {
  readonly attachments: readonly ComposerAttachment[];
  readonly onRemove: (id: string) => void;
  readonly className?: string | undefined;
};

/** The files picked for the next question: pictures as thumbnails, others with their name and size, each with a remove button. */
export const SelectedAttachmentsRow = ({ attachments, className, onRemove }: SelectedAttachmentsRowProps) => {
  const strings = useAgentStrings();
  const sources = usePreviewUrls(attachments);
  if (!attachments.length) {
    return null;
  }
  return (
    <div className={cx("str-agents__attachment-preview", className)}>
      {attachments.map(({ file, id }) => {
        const name = file.name || strings.unknownFileName;
        const source = sources[id];
        return (
          <div className="str-agents__attachment-preview__item" key={id}>
            <button
              aria-label={strings.removeAttachment(name)}
              className="str-agents__attachment-preview__delete-button"
              onClick={() => onRemove(id)}
              type="button"
            >
              <IconXmark />
            </button>
            {file.type.startsWith("image/") ? (
              <img alt={name} className="str-agents__attachment-preview__image" src={source} />
            ) : (
              <div className="str-agents__attachment-preview__item-content">
                <IconFile />
                <div className="str-agents__attachment-preview__file-metadata">
                  <div className="str-agents__attachment-preview__file-name" title={name}>
                    {name}
                  </div>
                  <div className="str-agents__attachment-preview__file-size">{fileSize.format(file.size)}</div>
                </div>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
};
