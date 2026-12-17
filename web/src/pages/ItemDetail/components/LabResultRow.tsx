/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { ChevronDown } from "lucide-react";
import { Fragment, type ComponentProps, type CSSProperties, type ReactNode } from "react";

import { cn } from "@/lib/utils";

import { CueRow } from "./CueList";
import { excerptTurns } from "./labMarks";
import { LAB_ACTION, LAB_META, LAB_META_STRONG } from "./labType";

// The one row of the Understory lab: Find a line and Describe on the Understory
// view, the title page's Find a line and Describe, and More like this. Above the
// line sits one meta line (title, episode, name of the video) whose middle the
// row's cue dot takes; the line or excerpt follows; Play sits beside the line,
// and on a phone under it; the picked row's still opens below them; the row's
// own actions (Show lines, Similar scenes) come last.

export function ResultRow({
  meta,
  metaId,
  play,
  playAtTop = false,
  still,
  actions,
  rowProps,
  className,
  style,
  children,
}: {
  /** The meta line: a `ResultMeta`. */
  meta?: ReactNode;
  /** The meta line's ID, for the Play pill to describe itself by. */
  metaId?: string;
  /** The row's Play pill. */
  play?: ReactNode;
  /** Keep Play on the row's first line instead of centering it: a tall row (a quote). */
  playAtTop?: boolean;
  /** The row's `LabStill`. */
  still?: ReactNode;
  /** The row's secondary buttons, then the panels they open. */
  actions?: ReactNode;
  /** Handlers and attributes of the lit part of the row. */
  rowProps?: ComponentProps<"div"> & { "data-line-key"?: string; "data-play-key"?: string };
  className?: string;
  style?: CSSProperties;
  /** The line, excerpt or lines of the result. */
  children: ReactNode;
}) {
  return (
    <CueRow wholeRow={false} className={cn("py-3", className)} style={style}>
      <div
        {...rowProps}
        data-cue=""
        className={cn(
          "group/row grid grid-cols-1 gap-x-4 gap-y-2 rounded-xl px-3 py-1 transition-colors sm:grid-cols-[minmax(0,1fr)_auto]",
          // A row that opens a still shows it can be pressed: a surface under the
          // pointer, and the pointer's own hand.
          still && "[@media(hover:hover)]:hover:bg-foreground/[0.05] cursor-pointer",
          rowProps?.className,
        )}
      >
        <div className="min-w-0 space-y-1">
          {meta && (
            <p
              id={metaId}
              data-cue-anchor=""
              className={cn(LAB_META, "flex min-w-0 flex-wrap items-baseline gap-x-1.5")}
            >
              {meta}
            </p>
          )}
          {children}
        </div>
        {play && (
          <div
            className={cn(
              "justify-self-start sm:justify-self-end",
              playAtTop ? "sm:self-start" : "sm:self-center",
            )}
          >
            {play}
          </div>
        )}
        {still}
      </div>
      {actions && <div className="mt-1 flex flex-wrap items-center gap-x-1 px-3">{actions}</div>}
    </CueRow>
  );
}

/**
 * A scene's excerpt, one turn to a line, starting at a line boundary. `className`
 * is the role's type (it may clamp the lines).
 */
export function Excerpt({ text, className }: { text: string; className: string }) {
  return (
    <div dir="auto" className={className}>
      {excerptTurns(text).map((turn, index) => (
        <span key={index} className="block">
          {turn}
        </span>
      ))}
    </div>
  );
}

/**
 * A row's secondary button: Scene lines, Similar scenes. One style for both, with
 * a chevron that turns when the panel it controls is open.
 */
export function ActionToggle({
  icon,
  open,
  controls,
  onClick,
  children,
}: {
  icon: ReactNode;
  open: boolean;
  /** The ID of the panel the button opens, while it is open. */
  controls?: string;
  onClick: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      aria-expanded={open}
      aria-controls={open ? controls : undefined}
      onClick={onClick}
      className={LAB_ACTION}
    >
      {icon}
      {children}
      <ChevronDown
        aria-hidden
        className={cn(
          "size-4 transition-transform motion-reduce:transition-none",
          open && "rotate-180",
        )}
      />
    </button>
  );
}

/**
 * The meta line: the video's name (a cross-title result) or its episode code in
 * bold, then the rest, with a middle dot between the parts.
 */
export function ResultMeta({
  name,
  episode,
  title,
  extra = [],
}: {
  /** The series or movie, for a result outside its own title. */
  name?: string;
  /** "S09E01". */
  episode?: string | null;
  title?: string;
  /** Further parts: the version, the part of the episode. */
  extra?: ReactNode[];
}) {
  const parts: ReactNode[] = [];
  if (name) parts.push(<b className={LAB_META_STRONG}>{name}</b>);
  if (episode) {
    parts.push(
      name ? (
        <span className="tabular-nums">{episode}</span>
      ) : (
        <b className={LAB_META_STRONG}>{episode}</b>
      ),
    );
  }
  if (title) {
    parts.push(
      <span dir="auto" className="bidi-text min-w-0 truncate">
        {title}
      </span>,
    );
  }
  parts.push(...extra.filter(Boolean));
  return (
    <>
      {parts.map((part, index) => (
        <Fragment key={index}>
          {index > 0 && <span aria-hidden>·</span>}
          {part}
        </Fragment>
      ))}
    </>
  );
}
