import type { SourcePart } from "@stream-io/stream-agents/chat";
import { hostOf } from "@stream-io/stream-agents/react";

import { safeLinkUrl } from "../internal/urls.js";
import { cx } from "../internal/utils.js";
import { useAgentStrings } from "../strings.js";

export type SourcesRowProps = {
  readonly sources: readonly SourcePart[];
  readonly className?: string | undefined;
};

/** The pages a reply cites, each a link with its title and site. Only web links open. */
export const SourcesRow = ({ className, sources }: SourcesRowProps) => {
  const strings = useAgentStrings();
  if (!sources.length) {
    return null;
  }
  return (
    <ul aria-label={strings.sources} className={cx("str-agents__sources", className)}>
      {sources.map((source) => {
        const href = safeLinkUrl(source.url);
        // Only a page that opens names its site: the text of any other address stays out of the page.
        const host = href ? hostOf(source.url) : "";
        const content = (
          <>
            <span className="str-agents__sources__title">{source.title || host}</span>
            <span className="str-agents__sources__host">{host}</span>
          </>
        );
        return (
          <li className="str-agents__sources__item" key={source.id}>
            {/* A page that is not a web page, such as `javascript:`, shows without a link. */}
            {href ? (
              <a className="str-agents__sources__link" href={href} rel="noopener noreferrer" target="_blank" title={source.citation}>
                {content}
              </a>
            ) : (
              <span className="str-agents__sources__link" title={source.citation}>
                {content}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
};
